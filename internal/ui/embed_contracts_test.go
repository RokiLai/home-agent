package ui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"homeagent/internal/device"
)

func TestGetIndexHTML(t *testing.T) {
	content, err := GetIndexHTML()
	if err != nil {
		t.Fatalf("GetIndexHTML failed: %v", err)
	}

	html := string(content)
	requiredStrings := []string{
		"HomeAgent",
		"pageDevices",
		"pageOnboarding",
		"pageGithub",
		"pageFiles",
		"pageSettings",
		"pageCommands",
		"mobileBottomNav",
		"themeToggleBtn",
		"app.js",
		"style.css",
	}

	for _, s := range requiredStrings {
		if !strings.Contains(html, s) {
			t.Errorf("GetIndexHTML missing required content %q", s)
		}
	}

	// 验证设备列表健康筛选 Pill 契约：仅保留 all, healthy, degraded, offline。
	for _, expectedFilter := range []string{
		`data-filter="all"`,
		`data-filter="healthy"`,
		`data-filter="degraded"`,
		`data-filter="offline"`,
	} {
		if !strings.Contains(html, expectedFilter) {
			t.Errorf("GetIndexHTML expected filter pill %s to be present", expectedFilter)
		}
	}

	// 负例断言：不得包含同步状态或已移除的在线连接态筛选按钮。
	for _, disallowedFilter := range []string{
		`data-filter="synced"`,
		`data-filter="pending"`,
		`data-filter="online"`,
	} {
		if strings.Contains(html, disallowedFilter) {
			t.Errorf("GetIndexHTML contains disallowed filter pill %s", disallowedFilter)
		}
	}
}

func TestHandler(t *testing.T) {
	h := Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 OK for /, got %d", rec.Code)
	}

	recCSS := httptest.NewRecorder()
	reqCSS := httptest.NewRequest("GET", "/style.css", nil)
	h.ServeHTTP(recCSS, reqCSS)
	if recCSS.Code != http.StatusOK {
		t.Errorf("expected 200 OK for /style.css, got %d", recCSS.Code)
	}
	cssBody := recCSS.Body.String()
	for _, expectedCSS := range []string{"@media (max-width: 640px)", `[data-theme="dark"]`, ".mobile-bottom-nav", "safe-area-inset-bottom"} {
		if !strings.Contains(cssBody, expectedCSS) {
			t.Errorf("expected style.css to contain %q", expectedCSS)
		}
	}

	for _, path := range []string{
		"/app.js",
		"/js/app.js",
		"/js/state.js",
		"/js/utils.js",
		"/js/api.js",
		"/js/auth.js",
		"/js/router.js",
		"/js/theme.js",
		"/js/onboarding.js",
		"/js/settings.js",
		"/js/modals.js",
		"/js/github.js",
		"/js/devices/render.js",
		"/js/devices/actions.js",
		"/js/idempotency.mjs",
	} {
		recJS := httptest.NewRecorder()
		reqJS := httptest.NewRequest("GET", path, nil)
		h.ServeHTTP(recJS, reqJS)
		if recJS.Code != http.StatusOK {
			t.Errorf("expected 200 OK for %s, got %d", path, recJS.Code)
		}
	}
}

// TestFrontendBackendFieldContracts 校验前后端全字段数据契约：
// 1. 通过 reflect 提取 device.Device 所有的 JSON 标签字段；
// 2. 检查前端所有 JS 模块中所有引用的 d.<property> 字段必须合法存在于后端模型；
// 3. 严格禁止出现未定义的野字段（如 d.version、d.hash）；
// 4. 验证所有核心业务字段在前端均有对应的处理或渲染绑定。
func TestFrontendBackendFieldContracts(t *testing.T) {
	var jsBuilder strings.Builder
	err := fs.WalkDir(staticFS, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".js") {
			content, err := staticFS.ReadFile(path)
			if err != nil {
				return err
			}
			jsBuilder.Write(content)
			jsBuilder.WriteString("\n")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("failed to walk staticFS: %v", err)
	}
	jsContent := jsBuilder.String()

	// 1. 反射收集 Device 结构体的全部 JSON 字段
	devType := reflect.TypeOf(device.Device{})
	validFields := make(map[string]bool)
	for i := 0; i < devType.NumField(); i++ {
		field := devType.Field(i)
		jsonTag := field.Tag.Get("json")
		if jsonTag == "" || jsonTag == "-" {
			continue
		}
		parts := strings.Split(jsonTag, ",")
		fieldName := parts[0]
		validFields[fieldName] = true
	}

	// 允许已知的扩展 DTO 字段（如 connected 和 ddns_domain 别名）
	validFields["connected"] = true
	validFields["ddns_domain"] = true
	validFields["health"] = true
	validFields["owner_username"] = true
	validFields["preferred_ssh_host"] = true
	validFields["preferred_ssh_command"] = true
	validFields["status"] = true // MVP legacy status compatibility check

	// 2. 提取前端代码中所有形如 `d.<property>` 的访问
	propRegex := regexp.MustCompile(`\bd\.([a-zA-Z0-9_]+)`)
	matches := propRegex.FindAllStringSubmatch(jsContent, -1)

	accessedFields := make(map[string]int)
	for _, m := range matches {
		if len(m) > 1 {
			prop := m[1]
			accessedFields[prop]++
			if !validFields[prop] {
				t.Errorf("contract violation: frontend accesses unregistered property d.%s (not present in device.Device)", prop)
			}
		}
	}

	// 3. 严格拦截已知的历史笔误字段
	disallowedFields := []string{"version", "hash"}
	for _, df := range disallowedFields {
		pattern := `\bd\.` + df + `\b`
		if matched, _ := regexp.MatchString(pattern, jsContent); matched {
			t.Errorf("disallowed legacy/typo field d.%s found in frontend! Must use d.applied_%s instead", df, df)
		}
	}

	// 4. 断言核心业务字段必须在前端被正常处理或绑定
	essentialFields := []string{
		"id",
		"hostname",
		"alias",
		"mac",
		"agent_version",
		"os",
		"arch",
		"ssh_user",
		"ssh_port",
		"addresses",
		"updated_at",
		"sync_status",
		"applied_hash",
		"github_sync_enabled",
		"github_status",
		"connected",
	}

	for _, ef := range essentialFields {
		if accessedFields[ef] == 0 {
			t.Errorf("missing essential contract field: d.%s is not referenced or handled in frontend", ef)
		}
	}

	// 5. 校验前端辅助函数的存在性与安全性
	for _, fn := range []string{"function getOSInfo", "function getOSIcon", "function sanitizeHost"} {
		if !strings.Contains(jsContent, fn) {
			t.Errorf("expected frontend to define helper function %q", fn)
		}
	}
}

func TestSyncHashPresentation(t *testing.T) {
	index, err := GetIndexHTML()
	if err != nil {
		t.Fatal(err)
	}
	var deviceJS strings.Builder
	err = fs.WalkDir(staticFS, "static/js/devices", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.HasSuffix(p, ".js") {
			data, readErr := staticFS.ReadFile(p)
			if readErr != nil {
				return readErr
			}
			deviceJS.Write(data)
			deviceJS.WriteString("\n")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	render := deviceJS.String()
	actions := render

	if !strings.Contains(string(index), "服务端配置 Hash") {
		t.Fatal("dashboard must label the server configuration hash")
	}
	if strings.Contains(string(index), "最新同步版本") || strings.Contains(render, "同步版本 / Hash") {
		t.Fatal("sync version must not be presented in the web UI")
	}
	for _, expected := range []string{"state.serverHash", "同步 Hash", "d.applied_hash", "上次同步"} {
		if !strings.Contains(render, expected) {
			t.Fatalf("device rendering missing %q", expected)
		}
	}
	if !strings.Contains(render, "formatRelativeTime(d.sync_updated_at)") {
		t.Fatal("device sync time must come from sync_updated_at without an online-time fallback")
	}
	if !strings.Contains(actions, "data.server_hash") {
		t.Fatal("device fetch must store the server hash returned by the API")
	}
}

// TestESMModuleImportsResolve 静态分析所有 ESM 模块的 import / export from 路径，
// 确保所有相对路径引用在嵌入的文件系统中真实有效，杜绝运行时 404。
func TestESMModuleImportsResolve(t *testing.T) {
	importRegex := regexp.MustCompile(`(?:import|export).*?from\s+['"]([^'"]+)['"]|(?:import\s+['"]([^'"]+)['"])`)

	err := fs.WalkDir(staticFS, "static", func(filePath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || (!strings.HasSuffix(filePath, ".js") && !strings.HasSuffix(filePath, ".mjs")) {
			return nil
		}

		content, err := staticFS.ReadFile(filePath)
		if err != nil {
			t.Fatalf("failed to read %s: %v", filePath, err)
		}

		dir := path.Dir(filePath)
		matches := importRegex.FindAllStringSubmatch(string(content), -1)
		for _, m := range matches {
			relImport := m[1]
			if relImport == "" {
				relImport = m[2]
			}
			if relImport == "" {
				continue
			}

			// 只校验相对路径导入（如 ./state.js, ../utils.js）
			if strings.HasPrefix(relImport, ".") {
				fileImport := strings.FieldsFunc(relImport, func(r rune) bool { return r == '?' || r == '#' })[0]
				targetPath := path.Clean(path.Join(dir, fileImport))
				if _, err := staticFS.Open(targetPath); err != nil {
					t.Errorf("broken ESM import in %s: cannot resolve %q (resolved to %q): %v", filePath, relImport, targetPath, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk failed: %v", err)
	}
}
