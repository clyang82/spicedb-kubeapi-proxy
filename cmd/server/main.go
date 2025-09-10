package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/authzed/spicedb-kubeapi-proxy/pkg/config/proxyrule"
	"github.com/authzed/spicedb-kubeapi-proxy/pkg/proxy"
	"github.com/authzed/spicedb-kubeapi-proxy/pkg/rules"
)

// Server wraps the embedded SpiceDB proxy for HTTP API access
type Server struct {
	component *ExampleComponent
	server    *http.Server
}

// ExampleComponent is the same component from our integration example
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
	opts.WorkflowDatabasePath = fmt.Sprintf("/tmp/proxy-workflow-%d.sqlite", time.Now().UnixNano())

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
			log.Printf("Proxy server error: %v", err)
		}
	}()

	return nil
}

// GetKubernetesClientForUser returns a Kubernetes client for a specific user
func (c *ExampleComponent) GetKubernetesClientForUser(username string, groups ...string) (*kubernetes.Clientset, error) {
	embeddedHTTP := c.proxySrv.GetEmbeddedClient(
		proxy.WithUser(username),
		proxy.WithGroups(groups...),
	)

	kubeClient, err := kubernetes.NewForConfigAndClient(proxy.EmbeddedRestConfig, embeddedHTTP)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes client: %w", err)
	}

	return kubeClient, nil
}

// CreateNamespaceAsUser creates a namespace as a specific user
func (c *ExampleComponent) CreateNamespaceAsUser(ctx context.Context, username, namespace string) error {
	client, err := c.GetKubernetesClientForUser(username, "users")
	if err != nil {
		return err
	}

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
	_, err = client.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})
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

// API Response types
type CreateNamespaceRequest struct {
	Username  string `json:"username"`
	Namespace string `json:"namespace"`
}

type ListNamespacesRequest struct {
	Username string `json:"username"`
}

type Response struct {
	Success bool        `json:"success"`
	Data    interface{} `json:"data,omitempty"`
	Error   string      `json:"error,omitempty"`
}

// NewServer creates a new HTTP server with the embedded proxy
func NewServer() (*Server, error) {
	// Get in-cluster config
	kubeConfig, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to get in-cluster config: %w", err)
	}

	// Create component
	component, err := NewExampleComponent(context.Background(), kubeConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create component: %w", err)
	}

	// Start the component
	if err := component.Start(context.Background()); err != nil {
		return nil, fmt.Errorf("failed to start component: %w", err)
	}

	// Wait for proxy to be ready
	time.Sleep(2 * time.Second)

	// Create HTTP server
	mux := http.NewServeMux()
	
	// Health endpoints
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})
	
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ready"))
	})

	// API endpoints
	mux.HandleFunc("/api/namespaces/create", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		var req CreateNamespaceRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, Response{Success: false, Error: "Invalid JSON"})
			return
		}

		if req.Username == "" || req.Namespace == "" {
			writeJSON(w, Response{Success: false, Error: "Username and namespace are required"})
			return
		}

		if err := component.CreateNamespaceAsUser(r.Context(), req.Username, req.Namespace); err != nil {
			writeJSON(w, Response{Success: false, Error: err.Error()})
			return
		}

		writeJSON(w, Response{Success: true, Data: map[string]string{"namespace": req.Namespace}})
	})

	mux.HandleFunc("/api/namespaces/list", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		var req ListNamespacesRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, Response{Success: false, Error: "Invalid JSON"})
			return
		}

		if req.Username == "" {
			writeJSON(w, Response{Success: false, Error: "Username is required"})
			return
		}

		namespaces, err := component.ListNamespacesAsUser(r.Context(), req.Username)
		if err != nil {
			writeJSON(w, Response{Success: false, Error: err.Error()})
			return
		}

		writeJSON(w, Response{Success: true, Data: map[string][]string{"namespaces": namespaces}})
	})

	// Example usage endpoint
	mux.HandleFunc("/api/demo", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		demo := map[string]interface{}{
			"message": "SpiceDB KubeAPI Proxy Integration Demo",
			"endpoints": map[string]string{
				"create_namespace": "POST /api/namespaces/create",
				"list_namespaces":  "POST /api/namespaces/list",
				"health":           "GET /healthz",
				"ready":            "GET /readyz",
			},
			"example_requests": map[string]interface{}{
				"create_namespace": map[string]string{
					"username":  "alice",
					"namespace": "alice-workspace",
				},
				"list_namespaces": map[string]string{
					"username": "alice",
				},
			},
		}

		writeJSON(w, Response{Success: true, Data: demo})
	})

	server := &http.Server{
		Addr:    ":8080",
		Handler: mux,
	}

	return &Server{
		component: component,
		server:    server,
	}, nil
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// Start starts the HTTP server
func (s *Server) Start() error {
	log.Printf("Starting server on %s", s.server.Addr)
	return s.server.ListenAndServe()
}

// Stop gracefully stops the server
func (s *Server) Stop(ctx context.Context) error {
	return s.server.Shutdown(ctx)
}

func main() {
	server, err := NewServer()
	if err != nil {
		log.Fatalf("Failed to create server: %v", err)
	}

	// Handle graceful shutdown
	_, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start server in goroutine
	go func() {
		if err := server.Start(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server failed: %v", err)
		}
	}()

	// Wait for interrupt signal
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	<-sigChan

	log.Println("Shutting down server...")

	// Graceful shutdown
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutdownCancel()

	if err := server.Stop(shutdownCtx); err != nil {
		log.Printf("Server shutdown error: %v", err)
	}

	log.Println("Server stopped")
}