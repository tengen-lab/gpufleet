package autodl

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestWalletBalanceMilliYuanMath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/dev/wallet/balance" || r.Method != http.MethodPost {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "tok-123" {
			t.Fatalf("missing auth header: %q", r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "Success",
			"msg":  "",
			"data": map[string]any{
				"assets":          29290,
				"blocked_asset":   1290,
				"accumulate":      120710,
				"voucher_balance": 5000,
			},
		})
	}))
	defer srv.Close()

	client := NewClient("tok-123", WithBaseURL(srv.URL))
	bal, err := client.GetWalletBalance(context.Background())
	if err != nil {
		t.Fatalf("GetWalletBalance: %v", err)
	}
	if got := bal.AvailableYuan(); got != 28.0 {
		t.Fatalf("AvailableYuan got %v, want 28.0", got)
	}
	if got := bal.VoucherYuan(); got != 5.0 {
		t.Fatalf("VoucherYuan got %v, want 5.0", got)
	}
}

func TestInstanceProGETQueryStringAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/dev/instance/pro/snapshot":
			if r.Method != http.MethodGet {
				t.Fatalf("expected GET, got %s", r.Method)
			}
			if r.ContentLength > 0 {
				t.Fatalf("snapshot GET must not send a request body")
			}
			if r.URL.Query().Get("instance_uuid") != "pro-abc" {
				t.Fatalf("expected query param instance_uuid=pro-abc, got %q", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "Success",
				"data": map[string]any{
					"region_sign":             "westDC2",
					"payg_price":              2680,
					"snapshot_gpu_alias_name": "RTX 4090",
					"ssh_command":             "ssh -p 12345 root@connect.example.autodl.com",
					"root_password":           "pass123",
				},
			})
		case "/api/v1/dev/instance/pro/create":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "TORealName",
				"msg":  "未完成实名认证,认证后才可使用",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient("tok", WithBaseURL(srv.URL))
	snap, err := client.GetInstanceProSnapshot(context.Background(), "pro-abc")
	if err != nil {
		t.Fatalf("GetInstanceProSnapshot: %v", err)
	}
	if snap.PaygYuanPerHour() != 2.68 || snap.SSHCommand == "" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	_, err = client.CreateInstancePro(context.Background(), CreateInstanceProRequest{
		GPUSpecUUID:  "v-48g",
		ReqGPUAmount: 1,
		ImageUUID:    "base-image-l2t43iu6uk",
	})
	if !errors.Is(err, ErrRealNameRequired) {
		t.Fatalf("expected ErrRealNameRequired, got %v", err)
	}
}

func TestSafeReleaseStateMachine(t *testing.T) {
	var phase atomic.Int32
	var powerOffCalls atomic.Int32
	var releaseCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/dev/instance/pro/status":
			n := phase.Add(1)
			st := StatusRunning
			if n == 2 {
				st = StatusShuttingDown
			} else if n >= 3 {
				st = StatusShutdown
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": st})
		case "/api/v1/dev/instance/pro/power_off":
			powerOffCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": nil})
		case "/api/v1/dev/instance/pro/release":
			if phase.Load() < 3 {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "BadRequest", "msg": "请在实例关机状态下执行释放操作"})
				return
			}
			releaseCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": nil})
		}
	}))
	defer srv.Close()

	client := NewClient("tok", WithBaseURL(srv.URL))
	var steps []string
	_, err := client.SafeReleaseInstancePro(context.Background(), "pro-1", 5*time.Millisecond, func(s string) {
		steps = append(steps, s)
	})
	if err != nil {
		t.Fatalf("SafeReleaseInstancePro: %v", err)
	}
	if powerOffCalls.Load() != 1 || releaseCalls.Load() != 1 {
		t.Fatalf("unexpected call counts power_off=%d release=%d", powerOffCalls.Load(), releaseCalls.Load())
	}
	if len(steps) < 4 || steps[len(steps)-1] != "released" {
		t.Fatalf("unexpected steps trace: %v", steps)
	}
}

func TestScanRegionsStockAndListInstancesNullableTime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/dev/machine/region/gpu_stock":
			var req RegionGPUStockRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			if req.RegionSign == "westDC2" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": "Success",
					"data": []map[string]any{
						{"RTX 4090": map[string]any{"idle_gpu_num": 15, "total_gpu_num": 100, "chip_corp": "nvidia", "cpu_arch": "x86"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "Success",
				"data": []map[string]any{
					{"RTX 4090D": map[string]any{"idle_gpu_num": 4, "total_gpu_num": 20}},
				},
			})
		case "/api/v1/dev/instance/pro/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "Success",
				"data": map[string]any{
					"list": []map[string]any{
						{
							"uuid":             "pro-123",
							"name":             "gpufleet-node",
							"region_sign":      "westDC2",
							"status":           "running",
							"req_gpu_amount":   1,
							"gpu_spec_uuid":    "v-48g",
							"started_at":       map[string]any{"Time": "2026-12-06T00:00:00+08:00", "Valid": true},
							"stopped_at":       map[string]any{"Time": "0001-01-01T00:00:00Z", "Valid": false},
							"expired_at":       nil,
							"created_at":       "2026-12-05T23:59:00+08:00",
						},
					},
					"page_index":   1,
					"page_size":    50,
					"max_page":     1,
					"result_total": 1,
				},
			})
		}
	}))
	defer srv.Close()

	client := NewClient("tok", WithBaseURL(srv.URL))
	items, err := client.ScanRegionsStock(context.Background(), []string{"westDC2", "beijingDC2"}, RegionGPUStockRequest{})
	if err != nil {
		t.Fatalf("ScanRegionsStock: %v", err)
	}
	if len(items) != 2 || items[1].SpecUUIDHint != "v-48g" || items[0].SpecUUIDHint != "4090D" {
		t.Fatalf("unexpected stock items: %+v", items)
	}

	instances, err := client.ListAllInstancesPro(context.Background())
	if err != nil {
		t.Fatalf("ListAllInstancesPro: %v", err)
	}
	if len(instances) != 1 || !instances[0].StartedAt.Valid || instances[0].StoppedAt.Valid {
		t.Fatalf("unexpected instances decode: %+v", instances)
	}
}
