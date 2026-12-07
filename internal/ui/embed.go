// Package ui 提供嵌入式 Web 控制面板（Dashboard）的静态资源与 HTML 模板。
package ui

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed static/* templates/*
var staticFS embed.FS

var (
	htmlIncludePattern = regexp.MustCompile(`(?m)^[ \t]*<!--\s*@include\s+(templates/[a-zA-Z0-9._/-]+)\s*-->[ \t]*\r?$`)
	cssImportPattern   = regexp.MustCompile(`(?m)^[ \t]*@import\s+url\(["']?(\./css/[a-zA-Z0-9._/-]+)["']?\);\s*\r?$`)
)

var assembledIndexHTML = sync.OnceValue(func() []byte {
	raw, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		panic(err)
	}
	return assembleHTML(raw)
})

var assembledStyleCSS = sync.OnceValue(func() []byte {
	raw, err := staticFS.ReadFile("static/style.css")
	if err != nil {
		panic(err)
	}
	return assembleCSS(raw)
})

func assembleHTML(raw []byte) []byte {
	text := string(raw)
	out := htmlIncludePattern.ReplaceAllStringFunc(text, func(match string) string {
		sub := htmlIncludePattern.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		part, err := staticFS.ReadFile(sub[1])
		if err != nil {
			panic(fmt.Errorf("missing embedded HTML template %q: %w", sub[1], err))
		}
		return trimSingleTrailingEOL(string(part))
	})
	return []byte(out)
}

func trimSingleTrailingEOL(s string) string {
	s = strings.TrimSuffix(s, "\n")
	return strings.TrimSuffix(s, "\r")
}

func assembleCSS(raw []byte) []byte {
	text := string(raw)
	out := cssImportPattern.ReplaceAllStringFunc(text, func(match string) string {
		sub := cssImportPattern.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		rel := strings.TrimPrefix(sub[1], "./")
		part, err := staticFS.ReadFile(path.Join("static", rel))
		if err != nil {
			panic(fmt.Errorf("missing embedded CSS module %q: %w", rel, err))
		}
		return trimSingleTrailingEOL(string(part))
	})
	return []byte(out)
}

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
		var data []byte
		var err error
		switch name {
		case "static/index.html":
			data = assembledIndexHTML()
		case "static/style.css":
			data = assembledStyleCSS()
		default:
			data, err = staticFS.ReadFile(name)
			if err != nil {
				return err
			}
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
		if r.URL.Path == "/index.html" {
			files.ServeHTTP(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}
		if tag, ok := tags[name]; ok && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			w.Header().Set("ETag", tag)
			// URLs are not content-addressed: always revalidate after a server upgrade.
			w.Header().Set("Cache-Control", "no-cache")
		}
		switch name {
		case "index.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(assembledIndexHTML()))
			return
		case "style.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			http.ServeContent(w, r, "style.css", time.Time{}, bytes.NewReader(assembledStyleCSS()))
			return
		}
		// FileServer/ServeContent retain redirects, ranges and conditional request semantics.
		files.ServeHTTP(w, r)
	})
}

// GetIndexHTML 读取并返回已嵌入并组装完成的 index.html 页面内容。
func GetIndexHTML() ([]byte, error) {
	data := assembledIndexHTML()
	out := make([]byte, len(data))
	copy(out, data)
	return out, nil
}
