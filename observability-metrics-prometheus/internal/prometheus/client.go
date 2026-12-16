// Copyright 2026 The OpenRiti Authors
// SPDX-License-Identifier: Apache-2.0

package prometheus

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/prometheus/client_golang/api"
	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
)

// Client wraps the Prometheus HTTP API client.
type Client struct {
	api     v1.API
	baseURL string
	logger  *slog.Logger
}

// TimeSeriesResponse represents a Prometheus range query response with time series data.
type TimeSeriesResponse struct {
	Status string         `json:"status"`
	Data   TimeSeriesData `json:"data"`
}

// TimeSeriesData contains the result type and time series results.
type TimeSeriesData struct {
	ResultType string       `json:"resultType"`
	Result     []TimeSeries `json:"result"`
}

// TimeSeries represents a single time series with metric labels and data points.
type TimeSeries struct {
	Metric map[string]string `json:"metric"`
	Values []DataPoint       `json:"values"`
}

// DataPoint represents a single timestamp-value pair in a time series.
type DataPoint struct {
	Timestamp float64 `json:"timestamp"`
	Value     string  `json:"value"`
}

// TimeValuePoint represents a simplified data point with ISO 8601 time format.
type TimeValuePoint struct {
	Time  string  `json:"time"`
	Value float64 `json:"value"`
}

// NewClient creates a new Prometheus API client.
func NewClient(address string, logger *slog.Logger) (*Client, error) {
	client, err := api.NewClient(api.Config{
		Address: address,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create prometheus client: %w", err)
	}

	v1api := v1.NewAPI(client)

	return &Client{
		baseURL: address,
		api:     v1api,
		logger:  logger,
	}, nil
}

// HealthCheck performs a health check on Prometheus by running a simple query.
func (c *Client) HealthCheck(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	_, _, _, err := c.api.Query(ctx, "up", time.Now())
	if err != nil {
		return fmt.Errorf("prometheus health check failed: %w", err)
	}

	return nil
}

// QueryRangeTimeSeries executes a PromQL range query and returns full time series data.
func (c *Client) QueryRangeTimeSeries(ctx context.Context, query string, start, end time.Time, step time.Duration) (*TimeSeriesResponse, error) {
	c.logger.Debug("Executing Prometheus range query",
		"start", start,
		"end", end,
		"step", step)

	r := v1.Range{
		Start: start,
		End:   end,
		Step:  step,
	}

	result, warnings, _, err := c.api.QueryRange(ctx, query, r)
	if err != nil {
		return nil, fmt.Errorf("failed to execute range query: %w", err)
	}

	if len(warnings) > 0 {
		c.logger.Warn("Prometheus range query returned warnings", "warnings", warnings)
	}

	tsResp := convertToTimeSeriesResponse(result)

	c.logger.Debug("Prometheus range query executed successfully",
		"series_count", len(tsResp.Data.Result))

	return tsResp, nil
}

// QueryInstant executes a PromQL instant query at the given time and returns results
// in the same TimeSeriesResponse format as QueryRangeTimeSeries.
func (c *Client) QueryInstant(ctx context.Context, query string, t time.Time) (*TimeSeriesResponse, error) {
	c.logger.Debug("Executing Prometheus instant query", "time", t)

	result, warnings, _, err := c.api.Query(ctx, query, t)
	if err != nil {
		return nil, fmt.Errorf("failed to execute instant query: %w", err)
	}

	if len(warnings) > 0 {
		c.logger.Warn("Prometheus instant query returned warnings", "warnings", warnings)
	}

	tsResp := convertToTimeSeriesResponse(result)

	c.logger.Debug("Prometheus instant query executed successfully",
		"series_count", len(tsResp.Data.Result))

	return tsResp, nil
}

func convertToTimeSeriesResponse(result model.Value) *TimeSeriesResponse {
	tsResp := &TimeSeriesResponse{
		Status: "success",
		Data: TimeSeriesData{
			ResultType: result.Type().String(),
			Result:     make([]TimeSeries, 0),
		},
	}

	switch v := result.(type) {
	case model.Vector:
		for _, sample := range v {
			metric := make(map[string]string)
			for k, val := range sample.Metric {
				metric[string(k)] = string(val)
			}
			ts := TimeSeries{
				Metric: metric,
				Values: []DataPoint{
					{
						Timestamp: float64(sample.Timestamp) / 1000,
						Value:     fmt.Sprintf("%v", sample.Value),
					},
				},
			}
			tsResp.Data.Result = append(tsResp.Data.Result, ts)
		}

	case model.Matrix:
		for _, stream := range v {
			metric := make(map[string]string)
			for k, val := range stream.Metric {
				metric[string(k)] = string(val)
			}
			values := make([]DataPoint, 0, len(stream.Values))
			for _, samplePair := range stream.Values {
				values = append(values, DataPoint{
					Timestamp: float64(samplePair.Timestamp) / 1000,
					Value:     fmt.Sprintf("%v", samplePair.Value),
				})
			}
			ts := TimeSeries{
				Metric: metric,
				Values: values,
			}
			tsResp.Data.Result = append(tsResp.Data.Result, ts)
		}

	case *model.Scalar:
		ts := TimeSeries{
			Metric: map[string]string{},
			Values: []DataPoint{
				{
					Timestamp: float64(v.Timestamp) / 1000,
					Value:     fmt.Sprintf("%v", v.Value),
				},
			},
		}
		tsResp.Data.Result = append(tsResp.Data.Result, ts)
	}

	return tsResp
}

// ConvertTimeSeriesToTimeValuePoints converts a TimeSeries to TimeValuePoint slice
// with ISO 8601 formatted timestamps and float64 values.
// Non-finite values (+Inf, -Inf, NaN) returned by Prometheus (e.g. from histogram_quantile
// with insufficient data) are skipped — JSON cannot represent them.
func ConvertTimeSeriesToTimeValuePoints(ts TimeSeries) []TimeValuePoint {
	points := make([]TimeValuePoint, 0, len(ts.Values))

	for _, dp := range ts.Values {
		secs := int64(dp.Timestamp)
		nsecs := int64((dp.Timestamp - float64(secs)) * 1e9)
		t := time.Unix(secs, nsecs).UTC()

		var value float64
		_, _ = fmt.Sscanf(dp.Value, "%f", &value)

		if math.IsInf(value, 0) || math.IsNaN(value) {
			continue
		}

		points = append(points, TimeValuePoint{
			Time:  t.Format(time.RFC3339Nano),
			Value: value,
		})
	}

	return points
}
