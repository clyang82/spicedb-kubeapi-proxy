# SpiceDB KubeAPI Proxy Embedded Mode Integration Guide

This guide shows how to integrate spicedb-kubeapi-proxy in embedded mode within your Go application.

## Overview

Embedded mode allows you to run the SpiceDB KubeAPI Proxy directly within your application without requiring TLS certificates or network ports. This is perfect for:

- Applications that need fine-grained Kubernetes authorization
- Multi-tenant systems with isolated resource access
- Development and testing environments
- Serverless or containerized deployments

## Quick Start

### 1. Add the Dependency

```bash
go get github.com/authzed/spicedb-kubeapi-proxy
```

### 2. Basic Integration

See `example_integration.go` for a complete working example. Here's the minimal setup:

```go
package main

import (
    "context"
    "github.com/authzed/spicedb-kubeapi-proxy/pkg/proxy"
    "k8s.io/client-go/rest"
)

func main() {
    ctx := context.Background()
    
    // Create embedded proxy options
    opts := proxy.NewOptions(
        proxy.WithEmbeddedProxy,
        proxy.WithEmbeddedSpiceDBBootstrap(bootstrapContent),
    )
    
    // Configure your backend Kubernetes cluster
    opts.RestConfigFunc = func() (*rest.Config, http.RoundTripper, error) {
        return myKubeConfig, myTransport, nil
    }
    
    // Complete and create the proxy
    completedConfig, _ := opts.Complete(ctx)
    proxySrv, _ := proxy.NewServer(ctx, completedConfig)
    
    // Start the proxy
    go proxySrv.Run(ctx)
    
    // Get authenticated client for user
    client := proxySrv.GetEmbeddedClient(
        proxy.WithUser("alice"),
        proxy.WithGroups("developers"),
    )
    
    // Use client with Kubernetes API
    kubeClient, _ := kubernetes.NewForConfigAndClient(proxy.EmbeddedRestConfig, client)
    pods, _ := kubeClient.CoreV1().Pods("default").List(ctx, metav1.ListOptions{})
}
```

### 3. Run Tests

```bash
# Run the integration tests
go test -v ./example_integration_test.go ./example_integration.go

# Run with race detection
go test -race -v ./example_integration_test.go ./example_integration.go

# Run benchmarks
go test -bench=. -v ./example_integration_test.go ./example_integration.go
```

## Configuration Options

### Embedded Mode Options

1. **Full Embedded (Proxy + SpiceDB)**
   ```go
   opts := proxy.NewOptions(proxy.WithEmbeddedProxy, proxy.WithEmbeddedSpiceDBBootstrap(content))
   ```

2. **Embedded Proxy with Remote SpiceDB**
   ```go
   opts := proxy.NewOptions(proxy.WithEmbeddedProxy)
   opts.SpiceDBOptions.SpiceDBEndpoint = "localhost:50051"
   opts.SpiceDBOptions.SecureSpiceDBTokensBySpace = "your-token"
   ```

3. **Regular Proxy with Embedded SpiceDB**
   ```go
   opts := proxy.NewOptions(proxy.WithEmbeddedSpiceDBBootstrap(content))
   ```

### Authentication Configuration

The embedded proxy uses HTTP headers for authentication:

- `X-Remote-User`: Username (required)
- `X-Remote-Group`: Group membership (multiple allowed)
- `X-Remote-Extra-*`: Extra attributes

You can customize header names:

```go
opts.Authentication.Embedded.UsernameHeaders = []string{"Custom-User"}
opts.Authentication.Embedded.GroupHeaders = []string{"Custom-Groups"}
opts.Authentication.Embedded.ExtraHeaderPrefixes = []string{"Custom-Extra-"}
```

### Authorization Rules

Define SpiceDB schema and authorization rules:

```go
bootstrapContent := map[string][]byte{
    "bootstrap.yaml": []byte(`schema: |-
      definition user {}
      definition namespace {
        relation creator: user
        permission admin = creator
      }
    relationships: |
    `),
}

rules := []proxyrule.Config{
    {
        Spec: proxyrule.Spec{
            Matches: []proxyrule.Match{{
                GroupVersion: "v1",
                Resource:     "namespaces",
                Verbs:        []string{"create"},
            }},
            Update: proxyrule.Update{
                CreateRelationships: []proxyrule.StringOrTemplate{{
                    Template: "namespace:{{name}}#creator@user:{{user.name}}",
                }},
            },
        },
    },
}
```

## Testing Your Integration

### Unit Tests

Use the provided test framework with envtest:

```go
func TestMyIntegration(t *testing.T) {
    // Start test Kubernetes API server
    testEnv := &envtest.Environment{}
    cfg, err := testEnv.Start()
    require.NoError(t, err)
    defer testEnv.Stop()
    
    // Create your component
    component, err := NewExampleComponent(ctx, cfg)
    require.NoError(t, err)
    
    // Test your logic
    err = component.CreateNamespaceAsUser(ctx, "alice", "test-ns")
    require.NoError(t, err)
}
```

### Integration Tests

The example includes comprehensive integration tests that cover:
- User isolation and access control
- Resource creation and authorization
- Multi-user scenarios
- Error handling for unauthorized access

### Performance Testing

Benchmark your embedded proxy:

```bash
go test -bench=BenchmarkEmbeddedProxy -v
```

## Production Considerations

### 1. Resource Management

```go
// Properly handle context cancellation
ctx, cancel := context.WithCancel(context.Background())
defer cancel()

// Graceful shutdown
go func() {
    <-ctx.Done()
    // Clean up resources
}()
```

### 2. Error Handling

```go
// Check for readiness before using
require.Eventually(t, func() bool {
    client, err := component.GetKubernetesClientForUser("test", "users")
    if err != nil {
        return false
    }
    _, err = client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
    return err == nil
}, 10*time.Second, 100*time.Millisecond)
```

### 3. Monitoring and Logging

The proxy inherits logging configuration from your application. Configure appropriate log levels for production.

### 4. Security Best Practices

- Always validate user input before creating Kubernetes clients
- Use proper RBAC rules in your SpiceDB schema
- Implement proper session management if needed
- Consider rate limiting for high-traffic scenarios

## Common Patterns

### Multi-Tenant Application

```go
type TenantManager struct {
    proxy *proxy.Server
}

func (tm *TenantManager) GetClientForTenant(tenantID, userID string) (*kubernetes.Clientset, error) {
    return tm.proxy.GetKubernetesClientForUser(
        userID,
        fmt.Sprintf("tenant:%s", tenantID),
    )
}
```

### Service Mesh Integration

```go
// Inject user context from service mesh headers
func (c *Component) GetClientFromRequest(req *http.Request) (*kubernetes.Clientset, error) {
    user := req.Header.Get("X-User-ID")
    groups := req.Header["X-User-Groups"]
    
    return c.GetKubernetesClientForUser(user, groups...)
}
```

### Caching Clients

```go
type ClientCache struct {
    cache map[string]*kubernetes.Clientset
    mutex sync.RWMutex
}

func (cc *ClientCache) GetOrCreateClient(user string, groups []string) (*kubernetes.Clientset, error) {
    key := fmt.Sprintf("%s:%s", user, strings.Join(groups, ","))
    
    cc.mutex.RLock()
    if client, exists := cc.cache[key]; exists {
        cc.mutex.RUnlock()
        return client, nil
    }
    cc.mutex.RUnlock()
    
    // Create new client and cache it
    // ... implementation
}
```

## Troubleshooting

### Common Issues

1. **Proxy not ready**: Wait for readiness before making requests
2. **Authorization denied**: Check SpiceDB schema and relationships
3. **Import errors**: Ensure all dependencies are properly imported
4. **Test failures**: Make sure envtest assets are properly configured

### Debug Mode

Enable debug logging:

```go
// Add debug logging configuration to your options
opts.LogLevel = "debug"
```

### Health Checks

Implement health checks for your embedded proxy:

```go
func (c *Component) HealthCheck(ctx context.Context) error {
    client := c.proxySrv.GetEmbeddedClient()
    _, err := client.Get("/healthz")
    return err
}
```

## Additional Resources

- [SpiceDB Documentation](https://docs.authzed.com/)
- [Kubernetes Client-Go](https://github.com/kubernetes/client-go)
- [Controller Runtime Envtest](https://book.kubebuilder.io/reference/envtest.html)
- [Example Integration Code](./example_integration.go)
- [Example Tests](./example_integration_test.go)