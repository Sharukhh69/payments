package metrics_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"google.golang.org/grpc"

	"github.com/sharukhh69/payment/internal/platform/metrics"
)

func TestMetricsEndpointAndHTTPMiddleware_NoDuplicatePanic(t *testing.T) {
	// Creating multiple registries in the same process must not panic.
	_ = metrics.NewRegistry("other")
	reg := metrics.NewRegistry("wallet")

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", reg.Handler())
	mux.HandleFunc("GET /v1/wallets/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := reg.HTTPMiddleware()(mux)

	for range 3 {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/wallets/abc", nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /v1/wallets/abc status = %d, want 200", rec.Code)
		}
	}

	mRec := httptest.NewRecorder()
	handler.ServeHTTP(mRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if mRec.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", mRec.Code)
	}

	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(mRec.Body)
	if err != nil {
		t.Fatalf("invalid prometheus exposition format: %v", err)
	}

	reqFamily, ok := families["http_requests_total"]
	if !ok {
		t.Fatal("missing http_requests_total in /metrics output")
	}
	if len(reqFamily.Metric) == 0 || reqFamily.Metric[0].Counter.GetValue() != 3 {
		t.Fatalf("expected http_requests_total == 3, got %+v", reqFamily.Metric)
	}

	if _, ok := families["http_request_duration_seconds"]; !ok {
		t.Fatal("missing http_request_duration_seconds in /metrics output")
	}
}

func TestGRPCMetrics(t *testing.T) {
	reg := metrics.NewRegistry("transfer")

	srvInterceptor := reg.UnaryServerInterceptor()
	_, err := srvInterceptor(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/wallet.v1.HoldService/Hold"}, func(ctx context.Context, req any) (any, error) {
		return "ok", nil
	})
	if err != nil {
		t.Fatalf("server interceptor: %v", err)
	}

	cliInterceptor := reg.UnaryClientInterceptor()
	err = cliInterceptor(context.Background(), "/wallet.v1.HoldService/Hold", nil, nil, nil, func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		return nil
	})
	if err != nil {
		t.Fatalf("client interceptor: %v", err)
	}

	mRec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(mRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := mRec.Body.String()
	for _, want := range []string{
		"grpc_server_requests_total",
		"grpc_server_duration_seconds",
		"grpc_client_requests_total",
		"grpc_client_duration_seconds",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in /metrics output", want)
		}
	}
}

func TestGrafanaDashboardAndPrometheusConfig(t *testing.T) {
	dashPath := filepath.Join("..", "..", "..", "deploy", "grafana", "provisioning", "dashboards", "payments-overview.json")
	raw, err := os.ReadFile(dashPath)
	if err != nil {
		t.Fatalf("read grafana dashboard: %v", err)
	}

	var dash struct {
		UID    string `json:"uid"`
		Title  string `json:"title"`
		Panels []struct {
			Title   string `json:"title"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(raw, &dash); err != nil {
		t.Fatalf("invalid dashboard JSON: %v", err)
	}
	if dash.UID == "" || dash.Title == "" || len(dash.Panels) == 0 {
		t.Fatalf("dashboard missing uid/title/panels: %+v", dash)
	}

	var allExprs strings.Builder
	for _, p := range dash.Panels {
		for _, tgt := range p.Targets {
			allExprs.WriteString(tgt.Expr)
			allExprs.WriteByte('\n')
		}
	}
	exprText := allExprs.String()

	expectedMetrics := []string{
		"http_requests_total",
		"http_request_duration_seconds_bucket",
		"transfer_saga_completed_total",
		"transfer_saga_step_retries_total",
		"outbox_pending_count",
		"outbox_publish_errors_total",
		"notification_dlq_items",
		"notification_emails_total",
		"notification_dlq_replays_total",
		"wallet_ledger_operations_total",
		"wallet_ledger_discrepancies_total",
	}
	for _, m := range expectedMetrics {
		if !strings.Contains(exprText, m) {
			t.Errorf("dashboard missing expected metric %q", m)
		}
	}

	promPath := filepath.Join("..", "..", "..", "deploy", "prometheus", "prometheus.yml")
	promRaw, err := os.ReadFile(promPath)
	if err != nil {
		t.Fatalf("read prometheus.yml: %v", err)
	}
	promText := string(promRaw)
	for _, svc := range []string{"gateway", "wallet", "auth", "transfer", "notification"} {
		if !strings.Contains(promText, "job_name: "+svc) {
			t.Errorf("prometheus.yml missing scrape job for %s", svc)
		}
	}
}
