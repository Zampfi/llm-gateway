package handlers

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/valyala/fasthttp"
)

func TestParseKubernetesQuantities(t *testing.T) {
	millicoreCases := []struct {
		quantity string
		want     int64
	}{
		{"1500m", 1500}, {"2", 2000}, {"0.5", 500}, {"250000n", 0}, {"2500000n", 3}, {"250000u", 250}, {"100m", 100},
	}
	for _, testCase := range millicoreCases {
		got, err := parseMillicores(testCase.quantity)
		if err != nil || got != testCase.want {
			t.Errorf("parseMillicores(%q) = %d, %v; want %d", testCase.quantity, got, err, testCase.want)
		}
	}
	byteCases := []struct {
		quantity string
		want     int64
	}{
		{"1536Mi", 1536 << 20}, {"4Gi", 4 << 30}, {"123456Ki", 123456 << 10}, {"123456", 123456}, {"1G", 1_000_000_000}, {"128974848", 128974848},
	}
	for _, testCase := range byteCases {
		got, err := parseBytes(testCase.quantity)
		if err != nil || got != testCase.want {
			t.Errorf("parseBytes(%q) = %d, %v; want %d", testCase.quantity, got, err, testCase.want)
		}
	}
	for _, malformed := range []string{"", "abc", "12Zi"} {
		if _, err := parseBytes(malformed); err == nil {
			t.Errorf("parseBytes(%q) expected an error", malformed)
		}
	}
}

func newFakeKubernetesAPI(t *testing.T, metricsStatus int) *httptest.Server {
	t.Helper()
	respondWith := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer test-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(body))
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/namespaces/theoros/pods", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("labelSelector") != "app=theoros" {
			t.Errorf("unexpected label selector %q", r.URL.RawQuery)
		}
		respondWith(`{"items":[{"metadata":{"name":"theoros-b"},"spec":{"nodeName":"node-1","containers":[
			{"resources":{"requests":{"cpu":"500m","memory":"1Gi"},"limits":{"cpu":"1","memory":"2Gi"}}},
			{"resources":{"requests":{"cpu":"100m"}}}]},
			"status":{"phase":"Running","podIP":"10.0.0.2","startTime":"2026-12-01T10:00:00Z",
			"conditions":[{"type":"Ready","status":"True"}],"containerStatuses":[{"restartCount":2},{"restartCount":1}]}},
			{"metadata":{"name":"theoros-a"},"spec":{"nodeName":"node-1","containers":[]},"status":{"phase":"Pending"}}]}`)(w, r)
	})
	mux.HandleFunc("/apis/metrics.k8s.io/v1beta1/namespaces/theoros/pods", func(w http.ResponseWriter, r *http.Request) {
		if metricsStatus != http.StatusOK {
			w.WriteHeader(metricsStatus)
			return
		}
		respondWith(`{"items":[{"metadata":{"name":"theoros-b"},"containers":[{"usage":{"cpu":"250000u","memory":"512Mi"}},{"usage":{"cpu":"50m","memory":"1Ki"}}]}]}`)(w, r)
	})
	mux.HandleFunc("/apis/autoscaling/v2/namespaces/theoros/horizontalpodautoscalers/theoros", respondWith(`{"spec":{"minReplicas":2,"maxReplicas":10,
		"metrics":[{"type":"Resource","resource":{"name":"cpu","target":{"averageUtilization":70}}}]},
		"status":{"currentReplicas":3,"desiredReplicas":4,"currentMetrics":[{"type":"Resource","resource":{"name":"cpu","current":{"averageUtilization":55}}}]}}`))
	mux.HandleFunc("/api/v1/nodes/node-1", respondWith(`{"metadata":{"labels":{"node.kubernetes.io/instance-type":"m7g.xlarge","karpenter.sh/capacity-type":"spot","topology.kubernetes.io/zone":"us-east-1a"}},
		"status":{"allocatable":{"cpu":"3920m","memory":"15Gi"}}}`))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func newClusterHandlerForTest(t *testing.T, fakeAPIURL string, writeToken bool) *ClusterPodsHandler {
	t.Helper()
	serviceAccountDir := t.TempDir()
	if writeToken {
		for name, content := range map[string]string{"token": "test-token\n", "namespace": "theoros\n"} {
			if err := os.WriteFile(filepath.Join(serviceAccountDir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return &ClusterPodsHandler{
		serviceAccountDir: serviceAccountDir,
		apiBaseURL:        fakeAPIURL,
		podSelector:       "app=theoros",
		hpaName:           "theoros",
		httpClient:        http.DefaultClient,
	}
}

func fetchClusterPods(t *testing.T, handler *ClusterPodsHandler) clusterPodsResponse {
	t.Helper()
	ctx := &fasthttp.RequestCtx{}
	handler.getPods(ctx)
	if ctx.Response.StatusCode() != fasthttp.StatusOK {
		t.Fatalf("status = %d, body %s", ctx.Response.StatusCode(), ctx.Response.Body())
	}
	var response clusterPodsResponse
	if err := json.Unmarshal(ctx.Response.Body(), &response); err != nil {
		t.Fatal(err)
	}
	return response
}

func TestClusterPodsHappyPath(t *testing.T) {
	handler := newClusterHandlerForTest(t, newFakeKubernetesAPI(t, http.StatusOK).URL, true)
	response := fetchClusterPods(t, handler)

	if !response.Available || response.Errors != nil || response.Namespace != "theoros" {
		t.Fatalf("unexpected response: %+v", response)
	}
	if len(response.Pods) != 2 || response.Pods[0].Name != "theoros-a" {
		t.Fatalf("pods = %+v", response.Pods)
	}
	pod := response.Pods[1]
	if !pod.Ready || pod.Restarts != 3 || pod.CPURequestMillicores != 600 || pod.CPULimitMillicores != 1000 ||
		pod.MemoryRequestBytes != 1<<30 || pod.MemoryLimitBytes != 2<<30 {
		t.Errorf("pod resources wrong: %+v", pod)
	}
	if pod.CPUUsageMillicores == nil || *pod.CPUUsageMillicores != 300 || *pod.MemoryUsageBytes != 512<<20+1<<10 {
		t.Errorf("pod usage wrong: %+v", pod)
	}
	if response.Pods[0].CPUUsageMillicores != nil {
		t.Errorf("pod without metrics must not report usage")
	}
	if len(response.Nodes) != 1 || response.Nodes[0].CapacityType != "spot" || response.Nodes[0].CPUAllocatableMillicores != 3920 ||
		response.Nodes[0].MemoryAllocatableBytes != 15<<30 {
		t.Errorf("nodes wrong: %+v", response.Nodes)
	}
	autoscaler := response.Autoscaler
	if autoscaler == nil || autoscaler.MinReplicas != 2 || autoscaler.DesiredReplicas != 4 ||
		*autoscaler.CPUTargetUtilizationPercent != 70 || *autoscaler.CPUCurrentUtilizationPercent != 55 {
		t.Errorf("autoscaler wrong: %+v", autoscaler)
	}
}

func TestClusterPodsMetricsForbiddenStillReturnsPods(t *testing.T) {
	handler := newClusterHandlerForTest(t, newFakeKubernetesAPI(t, http.StatusForbidden).URL, true)
	response := fetchClusterPods(t, handler)

	if !response.Available || len(response.Pods) != 2 || len(response.Nodes) != 1 || response.Autoscaler == nil {
		t.Fatalf("other sections must survive: %+v", response)
	}
	if response.Errors == nil || response.Errors.Metrics == "" || response.Errors.Nodes != "" || response.Errors.Autoscaler != "" {
		t.Errorf("errors = %+v", response.Errors)
	}
	if response.Pods[1].CPUUsageMillicores != nil {
		t.Errorf("usage must be absent when metrics failed")
	}
}

func TestClusterPodsWithoutServiceAccountIsUnavailable(t *testing.T) {
	handler := newClusterHandlerForTest(t, "http://unused.invalid", false)
	response := fetchClusterPods(t, handler)

	if response.Available || response.Reason == "" || len(response.Pods) != 0 {
		t.Errorf("unexpected response: %+v", response)
	}
}

func TestClusterPodsResponseIsCached(t *testing.T) {
	requests := 0
	fakeAPI := newFakeKubernetesAPI(t, http.StatusOK)
	counting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Redirect(w, r, fakeAPI.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	}))
	t.Cleanup(counting.Close)
	handler := newClusterHandlerForTest(t, counting.URL, true)

	fetchClusterPods(t, handler)
	afterFirst := requests
	fetchClusterPods(t, handler)
	if requests != afterFirst || afterFirst == 0 {
		t.Errorf("second call hit the API (%d -> %d requests)", afterFirst, requests)
	}
}

// The production path: HTTPS to the API server, trusted through the service-account ca.crt,
// with one client kept across refreshes rather than a new connection pool each time.
func TestClusterPodsOverServiceAccountTLS(t *testing.T) {
	plainAPI := newFakeKubernetesAPI(t, http.StatusOK)
	tlsAPI := httptest.NewTLSServer(plainAPI.Config.Handler)
	t.Cleanup(tlsAPI.Close)
	handler := newClusterHandlerForTest(t, tlsAPI.URL, true)
	handler.httpClient = nil
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsAPI.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(handler.serviceAccountDir, "ca.crt"), caPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	first := handler.assembleResponse(context.Background())
	if !first.Available || len(first.Pods) != 2 {
		t.Fatalf("over TLS: available=%v reason=%q pods=%d", first.Available, first.Reason, len(first.Pods))
	}
	kept := handler.httpClient
	if kept == nil {
		t.Fatal("client was not kept for later refreshes")
	}
	handler.assembleResponse(context.Background())
	if handler.httpClient != kept {
		t.Error("second refresh built a new client")
	}
}

func TestClusterPodsRejectsUntrustedAPIServer(t *testing.T) {
	tlsAPI := httptest.NewTLSServer(newFakeKubernetesAPI(t, http.StatusOK).Config.Handler)
	t.Cleanup(tlsAPI.Close)
	handler := newClusterHandlerForTest(t, tlsAPI.URL, true)
	handler.httpClient = nil
	// every httptest TLS server shares one built-in certificate, so make an unrelated CA
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "unrelated-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	wrongCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	if err := os.WriteFile(filepath.Join(handler.serviceAccountDir, "ca.crt"), wrongCA, 0o600); err != nil {
		t.Fatal(err)
	}
	if response := handler.assembleResponse(context.Background()); response.Available {
		t.Error("trusted an API server whose certificate is not signed by ca.crt")
	}
}
