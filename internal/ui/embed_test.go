package ui

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
)

func TestIdempotencyKeyBrowserCompatibility(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/idempotency.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("idempotency JavaScript tests failed: %v\n%s", err, output)
	}
}

func TestHealthHistoryFormattersAndTimeline(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/health-history-formatters.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("health history formatters JavaScript tests failed: %v\n%s", err, output)
	}
}

func TestDeviceListResponseRendersDOMWithoutUncaughtErrors(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/device-rendering.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("device rendering JavaScript tests failed: %v\n%s", err, output)
	}
}

func TestLogoutResponseRendersVisibleLoginPanel(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/auth-logout.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("logout JavaScript DOM test failed: %v\n%s", err, output)
	}
}

func TestUpgradeAllFrontendTracksFinalOutcomes(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/upgrade-results.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("upgrade results JavaScript tests failed: %v\n%s", err, output)
	}
}

func TestMobileResponsiveContractAndRendering(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test",
		"testdata/mobile-responsive.test.mjs",
		"testdata/mobile-responsive-forms.test.mjs",
		"testdata/mobile-responsive-focus.test.mjs",
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mobile responsive JavaScript DOM tests failed: %v\n%s", err, output)
	}
}

func TestMultiUserAndRBACDOMTests(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/multi-user-rbac.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("multi-user and RBAC DOM tests failed: %v\n%s", err, output)
	}
}

func TestFrontendSyntaxAndScopeIntegrity(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/frontend-syntax.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("frontend syntax and scope JavaScript tests failed: %v\n%s", err, output)
	}
}

func TestFileShareFrontendContract(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/fileshare.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fileshare JavaScript DOM tests failed: %v\n%s", err, output)
	}
}

func TestConsoleInformationArchitecturePhase1(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/console-ia-phase1.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("console IA phase 1 contract tests failed: %v\n%s", err, output)
	}
}

func TestConsoleInformationArchitecturePhase2(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/console-ia-phase2.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("console IA phase 2 contract tests failed: %v\n%s", err, output)
	}
}

func TestConsoleInformationArchitecturePhase3(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/console-ia-phase3.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("console IA phase 3 contract tests failed: %v\n%s", err, output)
	}
}

func TestUIBatch3Contracts(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/ui-batch3.test.mjs", "testdata/ui-batch3-devices.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("UI batch 3 contract tests failed: %v\n%s", err, output)
	}
}

func TestUIUXBatch1Contracts(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/ui-ux-batch1.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("UI UX batch 1 contract tests failed: %v\n%s", err, output)
	}
}

func TestUIUXBatch2Contracts(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/ui-ux-batch2.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("UI UX batch 2 contract tests failed: %v\n%s", err, output)
	}
}

func TestUIUXBatch3Contracts(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/ui-ux-batch3.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("UI UX batch 3 contract tests failed: %v\n%s", err, output)
	}
}

func TestSettingsUXBatch1Contracts(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/settings-ux-batch1.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("settings UX batch 1 contract tests failed: %v\n%s", err, output)
	}
}

func TestSettingsUXBatch2Contracts(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/settings-ux-batch2.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("settings UX batch 2 contract tests failed: %v\n%s", err, output)
	}
}

func TestSSHPortSettingsFrontendContract(t *testing.T) {
	cmd := exec.Command("node", "--test", "testdata/ssh-port-settings.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("SSH port frontend: %v\n%s", err, output)
	}
}

func TestPollingScheduler(t *testing.T) {
	t.Parallel()
	output, err := exec.Command("node", "--test", "testdata/polling.test.mjs").CombinedOutput()
	if err != nil {
		t.Fatalf("polling tests failed: %v\n%s", err, output)
	}
}

func TestStaticAssetConditionalCaching(t *testing.T) {
	handler := Handler()
	request := func(method, target, header, value string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, nil)
		if header != "" {
			req.Header.Set(header, value)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	for _, target := range []string{"/", "/js/app.js", "/style.css", "/js/polling.js"} {
		t.Run(target, func(t *testing.T) {
			original := request(http.MethodGet, target, "", "")
			if original.Code != http.StatusOK {
				t.Fatalf("status=%d", original.Code)
			}
			etag := original.Header().Get("ETag")
			if len(etag) != 66 || etag[0] != '"' || etag[65] != '"' {
				t.Fatalf("invalid content ETag %q", etag)
			}
			if original.Header().Get("Cache-Control") != "no-cache" {
				t.Fatal("assets must revalidate")
			}
			if original.Header().Get("Content-Type") == "" || original.Body.Len() == 0 {
				t.Fatal("asset body/type missing")
			}
			for _, match := range []string{etag, "W/" + etag, `"old", W/` + etag, "*"} {
				cached := request(http.MethodGet, target, "If-None-Match", match)
				if cached.Code != http.StatusNotModified || cached.Body.Len() != 0 || cached.Header().Get("ETag") != etag || cached.Header().Get("Cache-Control") != "no-cache" {
					t.Fatalf("conditional %q: status=%d headers=%v", match, cached.Code, cached.Header())
				}
			}
			miss := request(http.MethodGet, target, "If-None-Match", `"different-content"`)
			if miss.Code != http.StatusOK || miss.Body.String() != original.Body.String() {
				t.Fatal("stale ETag did not return current body")
			}
			head := request(http.MethodHead, target, "", "")
			if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("ETag") != etag || head.Header().Get("Content-Length") != original.Header().Get("Content-Length") {
				t.Fatal("HEAD changed asset semantics")
			}
			headCached := request(http.MethodHead, target, "If-None-Match", etag)
			if headCached.Code != http.StatusNotModified || headCached.Body.Len() != 0 {
				t.Fatal("conditional HEAD failed")
			}
		})
	}
	if assetETags()["js/app.js"] == assetETags()["style.css"] {
		t.Fatal("different content has same ETag")
	}
	ranged := request(http.MethodGet, "/js/app.js", "Range", "bytes=0-9")
	if ranged.Code != http.StatusPartialContent || ranged.Body.Len() != 10 {
		t.Fatal("range support changed")
	}
	missing := request(http.MethodGet, "/missing.js", "If-None-Match", "*")
	if missing.Code != http.StatusNotFound || missing.Header().Get("ETag") != "" {
		t.Fatal("missing asset became cache hit")
	}
	redirect := request(http.MethodGet, "/index.html", "", "")
	if redirect.Code != http.StatusMovedPermanently {
		t.Fatalf("index redirect changed: %d", redirect.Code)
	}
}

func TestUIPolishBatch4(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("node", "--test", "testdata/ui-polish-batch4.test.mjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ui polish batch 4 tests failed: %v\n%s", err, output)
	}
}
