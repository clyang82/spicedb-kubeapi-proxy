# Quick Deployment Guide

## Prerequisites
- OpenShift/Kubernetes cluster access
- Docker/Podman installed
- Access to `quay.io/clyang82` registry

## Step-by-Step Deployment

### 1. Build and Push Image
```bash
# Login to your Quay.io registry
docker login quay.io

# Build and push the image
./scripts/build-and-push.sh
```

### 2. Deploy to OpenShift
```bash
# Deploy everything
./scripts/deploy.sh

# Or deploy manually
oc apply -f deployment/rbac.yaml
oc apply -f deployment/deployment.yaml
oc apply -f deployment/route.yaml
```

### 3. Test the Deployment
```bash
# Automated testing
./scripts/test-deployment.sh

# Or get the route and test manually
ROUTE_URL=$(oc get route spicedb-proxy-integration -n spicedb-proxy -o jsonpath='{.spec.host}')
curl https://$ROUTE_URL/healthz
```

### 4. Manual Testing Examples
```bash
# Set base URL
export BASE_URL="https://$(oc get route spicedb-proxy-integration -n spicedb-proxy -o jsonpath='{.spec.host}')"

# Create namespace for Alice
curl -X POST $BASE_URL/api/namespaces/create \
  -H "Content-Type: application/json" \
  -d '{"username": "alice", "namespace": "alice-workspace"}' | jq

# List Alice's namespaces
curl -X POST $BASE_URL/api/namespaces/list \
  -H "Content-Type: application/json" \
  -d '{"username": "alice"}' | jq
```

### 5. Monitor and Debug
```bash
# Check pod status
oc get pods -n spicedb-proxy

# View logs
oc logs -f deployment/spicedb-proxy-integration -n spicedb-proxy

# Check authorization logs
oc logs -f deployment/spicedb-proxy-integration -n spicedb-proxy | grep authz
```

### 6. Cleanup
```bash
./scripts/cleanup.sh
```

## Expected Results

When testing user isolation, you should see:
- Alice can only see namespaces she created
- Bob can only see namespaces he created  
- SpiceDB authorization logs showing permission checks
- Proper HTTP responses with JSON data

## Troubleshooting

### Image Pull Issues
```bash
# Verify image exists
docker pull quay.io/clyang82/spicedb-proxy-integration:latest

# Check registry access
oc get secret -n spicedb-proxy
```

### RBAC Issues
```bash
# Check ServiceAccount
oc get sa spicedb-proxy-integration -n spicedb-proxy

# Check ClusterRoleBinding
oc describe clusterrolebinding spicedb-proxy-integration
```

### Route Issues
```bash
# Check route
oc get route spicedb-proxy-integration -n spicedb-proxy

# Test with port-forward
oc port-forward svc/spicedb-proxy-integration 8080:8080 -n spicedb-proxy
curl http://localhost:8080/healthz
```