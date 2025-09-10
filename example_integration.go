package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/authzed/spicedb-kubeapi-proxy/pkg/config/proxyrule"
	"github.com/authzed/spicedb-kubeapi-proxy/pkg/proxy"
	"github.com/authzed/spicedb-kubeapi-proxy/pkg/rules"
)

// ExampleComponent demonstrates how to integrate spicedb-kubeapi-proxy
// in embedded mode within your component
type ExampleComponent struct {
	proxySrv     *proxy.Server
	kubeClient   *kubernetes.Clientset
	embeddedHTTP *http.Client
}

// NewExampleComponent creates a new component with embedded spicedb-kubeapi-proxy
func NewExampleComponent(ctx context.Context, kubeConfig *rest.Config) (*ExampleComponent, error) {
	// Bootstrap content for SpiceDB schema - includes required workflow definitions
	bootstrapContent := map[string][]byte{
		"bootstrap.yaml": []byte(`schema: |-
  use expiration

  definition cluster {}
  definition user {}
  definition namespace {
    relation cluster: cluster
    relation creator: user
    relation viewer: user

    permission admin = creator
    permission edit = creator
    permission view = viewer + creator
    permission no_one_at_all = nil
  }
  definition pod {
    relation namespace: namespace
    relation creator: user
    relation viewer: user
    permission edit = creator
    permission view = viewer + creator
  }
  definition testresource {
    relation namespace: namespace
    relation creator: user
    relation viewer: user
    permission edit = creator
    permission view = viewer + creator
  }
  definition lock {
    relation workflow: workflow
  }
  definition workflow {
    relation idempotency_key: activity with expiration
  }
  definition activity{}
relationships: |
`),
	}

	// Create embedded proxy options
	opts := proxy.NewOptions(proxy.WithEmbeddedProxy, proxy.WithEmbeddedSpiceDBBootstrap(bootstrapContent))
	
	// Set workflow database to a unique path to avoid conflicts
	opts.WorkflowDatabasePath = fmt.Sprintf("/tmp/test-workflow-%d.sqlite", time.Now().UnixNano())

	// Configure backend Kubernetes cluster
	opts.RestConfigFunc = func() (*rest.Config, http.RoundTripper, error) {
		transport, err := rest.TransportFor(kubeConfig)
		if err != nil {
			return nil, nil, err
		}
		configCopy := rest.CopyConfig(kubeConfig)
		return configCopy, transport, nil
	}

	// Define authorization rules
	ruleConfigs := []proxyrule.Config{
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
		{
			Spec: proxyrule.Spec{
				Matches: []proxyrule.Match{{
					GroupVersion: "v1",
					Resource:     "namespaces",
					Verbs:        []string{"get"},
				}},
				Checks: []proxyrule.StringOrTemplate{{
					Template: "namespace:{{name}}#view@user:{{user.name}}",
				}},
			},
		},
		{
			Spec: proxyrule.Spec{
				Matches: []proxyrule.Match{{
					GroupVersion: "v1",
					Resource:     "namespaces",
					Verbs:        []string{"list"},
				}},
				PreFilters: []proxyrule.PreFilter{{
					FromObjectIDNameExpr:    "{{resourceId}}",
					LookupMatchingResources: &proxyrule.StringOrTemplate{Template: "namespace:$#view@user:{{user.name}}"},
				}},
			},
		},
		{
			Spec: proxyrule.Spec{
				Matches: []proxyrule.Match{{
					GroupVersion: "v1",
					Resource:     "pods",
					Verbs:        []string{"create"},
				}},
				Update: proxyrule.Update{
					CreateRelationships: []proxyrule.StringOrTemplate{{
						Template: "pod:{{name}}#creator@user:{{user.name}}",
					}, {
						Template: "pod:{{name}}#namespace@namespace:{{namespace}}",
					}},
				},
			},
		},
		{
			Spec: proxyrule.Spec{
				Matches: []proxyrule.Match{{
					GroupVersion: "v1",
					Resource:     "pods",
					Verbs:        []string{"get", "list", "delete"},
				}},
				Checks: []proxyrule.StringOrTemplate{{
					Template: "pod:{{name}}#edit@user:{{user.name}}",
				}},
			},
		},
	}

	matcher, err := rules.NewMapMatcher(ruleConfigs)
	if err != nil {
		return nil, fmt.Errorf("failed to create rule matcher: %w", err)
	}
	opts.Matcher = matcher

	// Complete configuration
	completedConfig, err := opts.Complete(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to complete proxy configuration: %w", err)
	}

	// Create proxy server
	proxySrv, err := proxy.NewServer(ctx, completedConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create proxy server: %w", err)
	}

	return &ExampleComponent{
		proxySrv: proxySrv,
	}, nil
}

// Start starts the embedded proxy server
func (c *ExampleComponent) Start(ctx context.Context) error {
	// Start proxy server in background
	go func() {
		if err := c.proxySrv.Run(ctx); err != nil && ctx.Err() == nil {
			fmt.Printf("Proxy server error: %v\n", err)
		}
	}()

	return nil
}

// GetKubernetesClientForUser returns a Kubernetes client for a specific user
// that goes through the embedded SpiceDB authorization
func (c *ExampleComponent) GetKubernetesClientForUser(username string, groups ...string) (*kubernetes.Clientset, error) {
	// Get embedded HTTP client with user authentication
	embeddedHTTP := c.proxySrv.GetEmbeddedClient(
		proxy.WithUser(username),
		proxy.WithGroups(groups...),
	)

	// Create Kubernetes client using embedded proxy
	kubeClient, err := kubernetes.NewForConfigAndClient(proxy.EmbeddedRestConfig, embeddedHTTP)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes client: %w", err)
	}

	return kubeClient, nil
}

// Example usage functions

// CreateNamespaceAsUser creates a namespace as a specific user
func (c *ExampleComponent) CreateNamespaceAsUser(ctx context.Context, username, namespace string) error {
	client, err := c.GetKubernetesClientForUser(username, "users")
	if err != nil {
		return err
	}

	ns := &metav1.ObjectMeta{Name: namespace}
	_, err = client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: *ns}, metav1.CreateOptions{})
	return err
}

// ListNamespacesAsUser lists namespaces that a user has access to
func (c *ExampleComponent) ListNamespacesAsUser(ctx context.Context, username string) ([]string, error) {
	client, err := c.GetKubernetesClientForUser(username, "users")
	if err != nil {
		return nil, err
	}

	namespaces, err := client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}

	var names []string
	for _, ns := range namespaces.Items {
		names = append(names, ns.Name)
	}
	return names, nil
}

// Example usage
func main() {
	ctx := context.Background()

	// Your existing Kubernetes configuration
	kubeConfig, err := rest.InClusterConfig()
	if err != nil {
		// Fallback to local kubeconfig for development
		kubeConfig, err = clientcmd.BuildConfigFromFlags("", filepath.Join(os.Getenv("HOME"), ".kube", "config"))
		if err != nil {
			panic(fmt.Sprintf("Failed to load kubeconfig: %v", err))
		}
	}

	// Create component with embedded proxy
	component, err := NewExampleComponent(ctx, kubeConfig)
	if err != nil {
		panic(fmt.Sprintf("Failed to create component: %v", err))
	}

	// Start the embedded proxy
	if err := component.Start(ctx); err != nil {
		panic(fmt.Sprintf("Failed to start component: %v", err))
	}

	// Wait for proxy to be ready (in real usage, you might have a proper readiness check)
	time.Sleep(2 * time.Second)

	// Example usage: create namespace as user "alice"
	if err := component.CreateNamespaceAsUser(ctx, "alice", "alice-workspace"); err != nil {
		fmt.Printf("Failed to create namespace: %v\n", err)
	} else {
		fmt.Println("Successfully created namespace alice-workspace")
	}

	// Example usage: list namespaces that alice can see
	namespaces, err := component.ListNamespacesAsUser(ctx, "alice")
	if err != nil {
		fmt.Printf("Failed to list namespaces: %v\n", err)
	} else {
		fmt.Printf("Alice can see namespaces: %v\n", namespaces)
	}

	// Example with different user
	if err := component.CreateNamespaceAsUser(ctx, "bob", "bob-workspace"); err != nil {
		fmt.Printf("Failed to create namespace for bob: %v\n", err)
	} else {
		fmt.Println("Successfully created namespace bob-workspace")
	}

	// Bob should only see his own namespace
	bobNamespaces, err := component.ListNamespacesAsUser(ctx, "bob")
	if err != nil {
		fmt.Printf("Failed to list namespaces for bob: %v\n", err)
	} else {
		fmt.Printf("Bob can see namespaces: %v\n", bobNamespaces)
	}

	fmt.Println("Example integration completed")
}