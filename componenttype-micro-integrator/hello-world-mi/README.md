# Hello World MI

A minimal REST API that responds with `{"Hello": "World"}` — a good starting point for deploying Choreo Integrator projects on OpenRiti.

**Source:** [openriti-platform/ecosystem-modules — hello-world-mi](https://github.com/openriti-platform/ecosystem-modules/tree/main/componenttype-micro-integrator/hello-world-mi)

## Endpoint

```
GET /HelloWorld  →  {"Hello": "World"}
```

## Prerequisites

- OpenRiti cluster running with control plane, data plane, and workflow plane installed.
- The `deployment/micro-integrator` component type and `micro-integrator-builder` workflow applied from the parent directory:

```bash
kubectl apply \
  -f ../micro-integrator-build.yaml \
  -f ../micro-integrator-builder.yaml \
  -f ../micro-integrator.yaml
```

## Deploy

### Option A: Backstage Portal

1. Navigate to your project in the Backstage portal and click **Create Component** from the Project Overview.

2. Choose **Micro Integrator** from the component templates.

   ![Choose Micro Integrator template](./step-02-choose-template.png)

3. Complete the required fields in the create form: enter a **Component Name**, and optionally a display name and description.

   ![Create component form](./step-03-create-form.png)

4. Set the deployment source to **Build from Source**, select **wso2-micro-integrator** as the build workflow, then provide the Git repository URL, branch, and application path.
   - Repository URL: `https://github.com/openriti-platform/ecosystem-modules`
   - Branch: `main`
   - Application path: `./componenttype-micro-integrator/hello-world-mi`

   ![Build from source configuration](./step-04-build-source.png)

5. Review the provided information and click **Create**.

6. From the component overview page, click **Build**. Once the build succeeds, click **Deploy**.

---

### Option B: kubectl

#### 1. Create the Component and trigger a build

```bash
kubectl apply -f - <<EOF
apiVersion: openriti.dev/v1alpha1
kind: Component
metadata:
  name: hello-world-mi
  namespace: default
spec:
  owner:
    projectName: default
  componentType:
    kind: ClusterComponentType
    name: deployment/micro-integrator
  autoDeploy: true
  workflow:
    kind: ClusterWorkflow
    name: micro-integrator-builder
    parameters:
      repository:
        url: "https://github.com/openriti-platform/ecosystem-modules"
        revision:
          branch: "main"
        appPath: "./componenttype-micro-integrator/hello-world-mi"
---
apiVersion: openriti.dev/v1alpha1
kind: WorkflowRun
metadata:
  name: hello-world-mi-build-01
  labels:
    openriti.dev/project: "default"
    openriti.dev/component: "hello-world-mi"
spec:
  workflow:
    kind: ClusterWorkflow
    name: micro-integrator-builder
    parameters:
      repository:
        url: "https://github.com/openriti-platform/ecosystem-modules"
        revision:
          branch: "main"
        appPath: "./componenttype-micro-integrator/hello-world-mi"
EOF
```

#### 2. Watch the build

```bash
kubectl get workflow hello-world-mi-build-01 -n workflows-default --watch
```

The build runs four steps: `checkout-source` → `build-image` → `publish-image` → `generate-workload-cr`. The `build-image` step downloads Maven dependencies and pulls `wso2/wso2mi:4.4.0` — expect 3–5 minutes on first run.

#### 3. Verify the deployment

```bash
kubectl get deployment -A -l openriti.dev/component=hello-world-mi
```

#### 4. Get the URL and invoke

Read the host, path, and port from the ReleaseBinding endpoint status. Use either the `http` or `https` block depending on which scheme you want to invoke.

**HTTP:**

```bash
HOSTNAME=$(kubectl get releasebinding -n default \
  -l openriti.dev/component=hello-world-mi \
  -o jsonpath='{.items[0].status.endpoints[0].externalURLs.http.host}')

PATH_PREFIX=$(kubectl get releasebinding -n default \
  -l openriti.dev/component=hello-world-mi \
  -o jsonpath='{.items[0].status.endpoints[0].externalURLs.http.path}')

PORT=$(kubectl get releasebinding -n default \
  -l openriti.dev/component=hello-world-mi \
  -o jsonpath='{.items[0].status.endpoints[0].externalURLs.http.port}')

curl "http://${HOSTNAME}:${PORT}${PATH_PREFIX}/HelloWorld"
```

**HTTPS:**

```bash
HOSTNAME=$(kubectl get releasebinding -n default \
  -l openriti.dev/component=hello-world-mi \
  -o jsonpath='{.items[0].status.endpoints[0].externalURLs.https.host}')

PATH_PREFIX=$(kubectl get releasebinding -n default \
  -l openriti.dev/component=hello-world-mi \
  -o jsonpath='{.items[0].status.endpoints[0].externalURLs.https.path}')

PORT=$(kubectl get releasebinding -n default \
  -l openriti.dev/component=hello-world-mi \
  -o jsonpath='{.items[0].status.endpoints[0].externalURLs.https.port}')

curl "https://${HOSTNAME}:${PORT}${PATH_PREFIX}/HelloWorld"
```

Expected response:

```json
{ "Hello": "World" }
```

## Clean up

```bash
kubectl delete component hello-world-mi -n default
kubectl delete workload hello-world-mi-workload -n default
```
