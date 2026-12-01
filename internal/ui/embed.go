// Package ui 提供嵌入式 Web 控制面板（Dashboard）的静态资源与 HTML 模板。
package ui

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
)

//go:embed static/*
var staticFS embed.FS

// Embedded assets are immutable for the lifetime of this process.
var assetETags = sync.OnceValue(func() map[string]string {
	tags := make(map[string]string)
	err := fs.WalkDir(staticFS, "static", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, err := staticFS.ReadFile(name)
		if err != nil {
			return err
		}
		tags[strings.TrimPrefix(name, "static/")] = fmt.Sprintf(`"%x"`, sha256.Sum256(data))
		return nil
	})
	if err != nil {
		panic(err)
	}
	return tags
})

// Handler 返回用于提供 Web 控制台静态资源（HTML、CSS、JS、图标）的 HTTP 处理器。
func Handler() http.Handler {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(sub))
	tags := assetETags()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}
		if tag, ok := tags[name]; ok && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			w.Header().Set("ETag", tag)
			// URLs are not content-addressed: always revalidate after a server upgrade.
			w.Header().Set("Cache-Control", "no-cache")
		}
		// FileServer/ServeContent retain redirects, ranges and conditional request semantics.
		files.ServeHTTP(w, r)
	})
}

// GetIndexHTML 读取并返回已嵌入的 index.html 页面内容。
func GetIndexHTML() ([]byte, error) {
	return staticFS.ReadFile("static/index.html")
}
