package handlers

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fasthttp/router"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/valyala/fasthttp"
)

const (
	clusterServiceAccountDir  = "/var/run/secrets/kubernetes.io/serviceaccount"
	clusterPodSelectorEnvVar  = "THEOROS_CLUSTER_POD_SELECTOR"
	clusterHPANameEnvVar      = "THEOROS_CLUSTER_HPA_NAME"
	clusterRequestTimeout     = 5 * time.Second
	clusterResponseCacheTTL   = 5 * time.Second
	clusterMaxKubernetesBytes = 8 << 20
)

type clusterPod struct {
	Name                 string     `json:"name"`
	Node                 string     `json:"node"`
	Phase                string     `json:"phase"`
	Ready                bool       `json:"ready"`
	Restarts             int64      `json:"restarts"`
	StartedAt            *time.Time `json:"started_at"`
	PodIP                string     `json:"pod_ip"`
	CPUUsageMillicores   *int64     `json:"cpu_usage_millicores,omitempty"`
	MemoryUsageBytes     *int64     `json:"memory_usage_bytes,omitempty"`
	CPURequestMillicores int64      `json:"cpu_request_millicores"`
	CPULimitMillicores   int64      `json:"cpu_limit_millicores"`
	MemoryRequestBytes   int64      `json:"memory_request_bytes"`
	MemoryLimitBytes     int64      `json:"memory_limit_bytes"`
}

type clusterNode struct {
	Name                     string `json:"name"`
	InstanceType             string `json:"instance_type"`
	CapacityType             string `json:"capacity_type"`
	Zone                     string `json:"zone"`
	CPUAllocatableMillicores int64  `json:"cpu_allocatable_millicores"`
	MemoryAllocatableBytes   int64  `json:"memory_allocatable_bytes"`
}

type clusterAutoscaler struct {
	Name                         string `json:"name"`
	MinReplicas                  int64  `json:"min_replicas"`
	MaxReplicas                  int64  `json:"max_replicas"`
	CurrentReplicas              int64  `json:"current_replicas"`
	DesiredReplicas              int64  `json:"desired_replicas"`
	CPUTargetUtilizationPercent  *int64 `json:"cpu_target_utilization_percent,omitempty"`
	CPUCurrentUtilizationPercent *int64 `json:"cpu_current_utilization_percent,omitempty"`
}

type clusterSectionErrors struct {
	Metrics    string `json:"metrics,omitempty"`
	Nodes      string `json:"nodes,omitempty"`
	Autoscaler string `json:"autoscaler,omitempty"`
}

type clusterPodsResponse struct {
	Available   bool                  `json:"available"`
	Reason      string                `json:"reason,omitempty"`
	Namespace   string                `json:"namespace"`
	GeneratedAt time.Time             `json:"generated_at"`
	Pods        []clusterPod          `json:"pods"`
	Nodes       []clusterNode         `json:"nodes"`
	Autoscaler  *clusterAutoscaler    `json:"autoscaler,omitempty"`
	Errors      *clusterSectionErrors `json:"errors,omitempty"`
}

// ClusterPodsHandler reports the gateway's own pods from the Kubernetes API using the
// pod's service-account credentials. It is read-only.
type ClusterPodsHandler struct {
	serviceAccountDir string
	apiBaseURL        string // empty: derived from KUBERNETES_SERVICE_HOST/PORT
	podSelector       string
	hpaName           string
	httpClient        *http.Client // nil: built from the service-account CA on first use

	cacheMu     sync.Mutex
	cached      *clusterPodsResponse
	cachedUntil time.Time
}

// NewClusterPodsHandler reads its configuration from the THEOROS_CLUSTER_* env vars.
func NewClusterPodsHandler() *ClusterPodsHandler {
	return &ClusterPodsHandler{
		serviceAccountDir: clusterServiceAccountDir,
		podSelector:       os.Getenv(clusterPodSelectorEnvVar),
		hpaName:           os.Getenv(clusterHPANameEnvVar),
	}
}

// RegisterRoutes registers the cluster routes.
func (h *ClusterPodsHandler) RegisterRoutes(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
	r.GET("/api/cluster/pods", lib.ChainMiddlewares(h.getPods, middlewares...))
}

func (h *ClusterPodsHandler) getPods(ctx *fasthttp.RequestCtx) {
	h.cacheMu.Lock()
	defer h.cacheMu.Unlock()
	if h.cached != nil && time.Now().Before(h.cachedUntil) {
		SendJSON(ctx, h.cached)
		return
	}
	workCtx, cancel := RequestWorkContext(ctx, 4*clusterRequestTimeout)
	defer cancel()
	response := h.assembleResponse(workCtx)
	h.cached = response
	h.cachedUntil = time.Now().Add(clusterResponseCacheTTL)
	SendJSON(ctx, response)
}

func (h *ClusterPodsHandler) assembleResponse(ctx context.Context) *clusterPodsResponse {
	response := &clusterPodsResponse{GeneratedAt: time.Now().UTC(), Pods: []clusterPod{}, Nodes: []clusterNode{}}
	tokenBytes, tokenErr := os.ReadFile(h.serviceAccountDir + "/token")
	namespaceBytes, namespaceErr := os.ReadFile(h.serviceAccountDir + "/namespace")
	if tokenErr != nil || namespaceErr != nil {
		response.Reason = "not running in Kubernetes: no service-account credentials found"
		return response
	}
	if h.podSelector == "" {
		response.Reason = clusterPodSelectorEnvVar + " is not set"
		return response
	}
	namespace := strings.TrimSpace(string(namespaceBytes))
	response.Namespace = namespace
	client := &kubernetesClient{
		httpClient: h.httpClient,
		baseURL:    h.apiBaseURL,
		token:      strings.TrimSpace(string(tokenBytes)),
	}
	if client.baseURL == "" {
		client.baseURL = "https://" + net.JoinHostPort(os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT"))
	}
	if client.httpClient == nil {
		httpClient, err := newServiceAccountHTTPClient(h.serviceAccountDir + "/ca.crt")
		if err != nil {
			response.Reason = "cannot build Kubernetes API client: " + err.Error()
			return response
		}
		// Kept for later refreshes (getPods holds cacheMu here): a new Transport per refresh
		// would leave its keep-alive connection to the API server open forever.
		h.httpClient, client.httpClient = httpClient, httpClient
	}

	var podList kubePodList
	podsPath := fmt.Sprintf("/api/v1/namespaces/%s/pods?labelSelector=%s", namespace, url.QueryEscape(h.podSelector))
	if err := client.getJSON(ctx, podsPath, &podList); err != nil {
		response.Reason = "cannot list pods: " + err.Error()
		return response
	}
	response.Available = true
	errs := clusterSectionErrors{}

	usageByPod, metricsErr := client.podUsage(ctx, namespace, h.podSelector)
	if metricsErr != nil {
		errs.Metrics = metricsErr.Error()
	}
	response.Pods = buildClusterPods(podList, usageByPod)
	response.Nodes, errs.Nodes = client.nodesFor(ctx, response.Pods)
	if h.hpaName != "" {
		response.Autoscaler, errs.Autoscaler = client.autoscaler(ctx, namespace, h.hpaName)
	}
	if errs != (clusterSectionErrors{}) {
		response.Errors = &errs
	}
	return response
}

func newServiceAccountHTTPClient(caPath string) (*http.Client, error) {
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("no certificates in %s", caPath)
	}
	return &http.Client{
		Timeout: clusterRequestTimeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			IdleConnTimeout: 90 * time.Second,
		},
	}, nil
}

type kubernetesClient struct {
	httpClient *http.Client
	baseURL    string
	token      string
}

func (c *kubernetesClient) getJSON(ctx context.Context, path string, into any) error {
	requestCtx, cancel := context.WithTimeout(ctx, clusterRequestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("Accept", "application/json")
	response, err := c.httpClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("kubernetes API returned %s for %s", response.Status, strings.SplitN(path, "?", 2)[0])
	}
	return json.NewDecoder(io.LimitReader(response.Body, clusterMaxKubernetesBytes)).Decode(into)
}

type kubeContainerResources struct {
	Requests map[string]string `json:"requests"`
	Limits   map[string]string `json:"limits"`
}

type kubePodList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			NodeName   string `json:"nodeName"`
			Containers []struct {
				Resources kubeContainerResources `json:"resources"`
			} `json:"containers"`
		} `json:"spec"`
		Status struct {
			Phase     string     `json:"phase"`
			PodIP     string     `json:"podIP"`
			StartTime *time.Time `json:"startTime"`
			// Conditions and container statuses give readiness and restart counts.
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
			ContainerStatuses []struct {
				RestartCount int64 `json:"restartCount"`
			} `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

type podUsage struct {
	cpuMillicores int64
	memoryBytes   int64
}

func (c *kubernetesClient) podUsage(ctx context.Context, namespace, selector string) (map[string]podUsage, error) {
	var metrics struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Containers []struct {
				Usage map[string]string `json:"usage"`
			} `json:"containers"`
		} `json:"items"`
	}
	path := fmt.Sprintf("/apis/metrics.k8s.io/v1beta1/namespaces/%s/pods?labelSelector=%s", namespace, url.QueryEscape(selector))
	if err := c.getJSON(ctx, path, &metrics); err != nil {
		return nil, err
	}
	usageByPod := make(map[string]podUsage, len(metrics.Items))
	for _, item := range metrics.Items {
		var total podUsage
		for _, container := range item.Containers {
			total.cpuMillicores += quantityOrZero(container.Usage["cpu"], parseMillicores)
			total.memoryBytes += quantityOrZero(container.Usage["memory"], parseBytes)
		}
		usageByPod[item.Metadata.Name] = total
	}
	return usageByPod, nil
}

// quantityOrZero treats a missing or malformed quantity as zero so one bad field
// does not hide the rest of the pod.
func quantityOrZero(quantity string, parse func(string) (int64, error)) int64 {
	if quantity == "" {
		return 0
	}
	value, err := parse(quantity)
	if err != nil {
		return 0
	}
	return value
}

func buildClusterPods(podList kubePodList, usageByPod map[string]podUsage) []clusterPod {
	pods := make([]clusterPod, 0, len(podList.Items))
	for _, item := range podList.Items {
		pod := clusterPod{
			Name:      item.Metadata.Name,
			Node:      item.Spec.NodeName,
			Phase:     item.Status.Phase,
			PodIP:     item.Status.PodIP,
			StartedAt: item.Status.StartTime,
		}
		for _, condition := range item.Status.Conditions {
			if condition.Type == "Ready" {
				pod.Ready = condition.Status == "True"
			}
		}
		for _, status := range item.Status.ContainerStatuses {
			pod.Restarts += status.RestartCount
		}
		for _, container := range item.Spec.Containers {
			pod.CPURequestMillicores += quantityOrZero(container.Resources.Requests["cpu"], parseMillicores)
			pod.CPULimitMillicores += quantityOrZero(container.Resources.Limits["cpu"], parseMillicores)
			pod.MemoryRequestBytes += quantityOrZero(container.Resources.Requests["memory"], parseBytes)
			pod.MemoryLimitBytes += quantityOrZero(container.Resources.Limits["memory"], parseBytes)
		}
		if usage, found := usageByPod[pod.Name]; found {
			cpu, memory := usage.cpuMillicores, usage.memoryBytes
			pod.CPUUsageMillicores, pod.MemoryUsageBytes = &cpu, &memory
		}
		pods = append(pods, pod)
	}
	sort.Slice(pods, func(i, j int) bool { return pods[i].Name < pods[j].Name })
	return pods
}

func (c *kubernetesClient) nodesFor(ctx context.Context, pods []clusterPod) ([]clusterNode, string) {
	nodeNames := map[string]struct{}{}
	for _, pod := range pods {
		if pod.Node != "" {
			nodeNames[pod.Node] = struct{}{}
		}
	}
	nodes := make([]clusterNode, 0, len(nodeNames))
	var firstErr error
	for name := range nodeNames {
		var node struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Status struct {
				Allocatable map[string]string `json:"allocatable"`
			} `json:"status"`
		}
		if err := c.getJSON(ctx, "/api/v1/nodes/"+url.PathEscape(name), &node); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		labels := node.Metadata.Labels
		nodes = append(nodes, clusterNode{
			Name:                     name,
			InstanceType:             labels["node.kubernetes.io/instance-type"],
			CapacityType:             labels["karpenter.sh/capacity-type"],
			Zone:                     labels["topology.kubernetes.io/zone"],
			CPUAllocatableMillicores: quantityOrZero(node.Status.Allocatable["cpu"], parseMillicores),
			MemoryAllocatableBytes:   quantityOrZero(node.Status.Allocatable["memory"], parseBytes),
		})
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	if firstErr != nil {
		return nodes, firstErr.Error()
	}
	return nodes, ""
}

func (c *kubernetesClient) autoscaler(ctx context.Context, namespace, name string) (*clusterAutoscaler, string) {
	var hpa struct {
		Spec struct {
			MinReplicas *int64 `json:"minReplicas"`
			MaxReplicas int64  `json:"maxReplicas"`
			Metrics     []struct {
				Type     string `json:"type"`
				Resource *struct {
					Name   string `json:"name"`
					Target struct {
						AverageUtilization *int64 `json:"averageUtilization"`
					} `json:"target"`
				} `json:"resource"`
			} `json:"metrics"`
		} `json:"spec"`
		Status struct {
			CurrentReplicas int64 `json:"currentReplicas"`
			DesiredReplicas int64 `json:"desiredReplicas"`
			CurrentMetrics  []struct {
				Type     string `json:"type"`
				Resource *struct {
					Name    string `json:"name"`
					Current struct {
						AverageUtilization *int64 `json:"averageUtilization"`
					} `json:"current"`
				} `json:"resource"`
			} `json:"currentMetrics"`
		} `json:"status"`
	}
	path := fmt.Sprintf("/apis/autoscaling/v2/namespaces/%s/horizontalpodautoscalers/%s", namespace, url.PathEscape(name))
	if err := c.getJSON(ctx, path, &hpa); err != nil {
		return nil, err.Error()
	}
	autoscaler := &clusterAutoscaler{
		Name:            name,
		MinReplicas:     1, // Kubernetes default when minReplicas is unset
		MaxReplicas:     hpa.Spec.MaxReplicas,
		CurrentReplicas: hpa.Status.CurrentReplicas,
		DesiredReplicas: hpa.Status.DesiredReplicas,
	}
	if hpa.Spec.MinReplicas != nil {
		autoscaler.MinReplicas = *hpa.Spec.MinReplicas
	}
	for _, metric := range hpa.Spec.Metrics {
		if metric.Type == "Resource" && metric.Resource != nil && metric.Resource.Name == "cpu" {
			autoscaler.CPUTargetUtilizationPercent = metric.Resource.Target.AverageUtilization
		}
	}
	for _, metric := range hpa.Status.CurrentMetrics {
		if metric.Type == "Resource" && metric.Resource != nil && metric.Resource.Name == "cpu" {
			autoscaler.CPUCurrentUtilizationPercent = metric.Resource.Current.AverageUtilization
		}
	}
	return autoscaler, ""
}
