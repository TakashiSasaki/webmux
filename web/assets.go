package web

import (
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed favicon.svg favicon.ico ICONS.txt server-icons.json icons/*
var assetsFS embed.FS

var (
	assetVersion   string
	defaultDataPNG string
	defaultDataSVG string
)

func init() {
	svgBytes, err := assetsFS.ReadFile("favicon.svg")
	if err != nil {
		panic("missing embedded favicon.svg: " + err.Error())
	}
	png512Bytes, err := assetsFS.ReadFile("icons/icon-512.png")
	if err != nil {
		panic("missing embedded icons/icon-512.png: " + err.Error())
	}
	png48Bytes, err := assetsFS.ReadFile("icons/icon-48.png")
	if err != nil {
		panic("missing embedded icons/icon-48.png: " + err.Error())
	}

	h := sha256.New()
	_, _ = h.Write(svgBytes)
	_, _ = h.Write(png512Bytes)
	assetVersion = hex.EncodeToString(h.Sum(nil))[:12]

	defaultDataPNG = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png48Bytes)
	defaultDataSVG = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(svgBytes)
}

// AssetVersion returns the 12-character SHA-256 content version hash of the embedded icon artwork.
func AssetVersion() string {
	return assetVersion
}

// ResolveServerIcons returns the MCP Implementation.Icons slice and optional WebsiteURL.
// Precedence:
//  1. Explicit JSON icons file (iconsFilePath), if non-empty.
//  2. Public HTTPS/HTTP base URL (publicBaseURL, e.g. "https://webmux.moukaeritai.work"),
//     producing PNG (512x512) first and SVG (any) second with ?v=<hash>.
//  3. Embedded RFC 2397 data: URIs (48x48 PNG + scalable SVG) so STDIO and localhost
//     clients receive icons immediately without requiring an external web server.
func ResolveServerIcons(publicBaseURL, iconsFilePath string) ([]mcp.Icon, string, error) {
	base := strings.TrimRight(strings.TrimSpace(publicBaseURL), "/")
	var websiteURL string
	if base != "" {
		websiteURL = base + "/"
	}

	if trimmedFile := strings.TrimSpace(iconsFilePath); trimmedFile != "" {
		raw, err := os.ReadFile(trimmedFile)
		if err != nil {
			return nil, "", fmt.Errorf("read server icons file %q: %w", trimmedFile, err)
		}
		var icons []mcp.Icon
		if err := json.Unmarshal(raw, &icons); err != nil {
			return nil, "", fmt.Errorf("parse server icons file %q: %w", trimmedFile, err)
		}
		return icons, websiteURL, nil
	}

	if base != "" {
		return []mcp.Icon{
			{
				Source:   fmt.Sprintf("%s/icons/icon-512.png?v=%s", base, assetVersion),
				MIMEType: "image/png",
				Sizes:    []string{"512x512"},
			},
			{
				Source:   fmt.Sprintf("%s/favicon.svg?v=%s", base, assetVersion),
				MIMEType: "image/svg+xml",
				Sizes:    []string{"any"},
			},
		}, websiteURL, nil
	}

	return []mcp.Icon{
		{
			Source:   defaultDataPNG,
			MIMEType: "image/png",
			Sizes:    []string{"48x48"},
		},
		{
			Source:   defaultDataSVG,
			MIMEType: "image/svg+xml",
			Sizes:    []string{"any"},
		},
	}, "", nil
}

// RegisterStaticRoutes attaches public static icon handlers (/favicon.svg, /favicon.ico,
// /icons/*, /server-icons.json) to the given HTTP ServeMux.
func RegisterStaticRoutes(mux *http.ServeMux, publicBaseURL string) {
	etag := `"` + assetVersion + `"`
	serveEmbedded := func(relPath, contentType string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			data, err := fs.ReadFile(assetsFS, relPath)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Cache-Control", "public, max-age=86400")
			w.Header().Set("ETag", etag)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(data)
			}
		}
	}

	mux.HandleFunc("/favicon.svg", serveEmbedded("favicon.svg", "image/svg+xml"))
	mux.HandleFunc("/favicon.ico", serveEmbedded("favicon.ico", "image/x-icon"))
	mux.HandleFunc("/server-icons.json", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		base := strings.TrimRight(strings.TrimSpace(publicBaseURL), "/")
		icons := []mcp.Icon{
			{
				Source:   fmt.Sprintf("%s/icons/icon-512.png?v=%s", base, assetVersion),
				MIMEType: "image/png",
				Sizes:    []string{"512x512"},
			},
			{
				Source:   fmt.Sprintf("%s/favicon.svg?v=%s", base, assetVersion),
				MIMEType: "image/svg+xml",
				Sizes:    []string{"any"},
			},
		}
		data, err := json.MarshalIndent(icons, "", "  ")
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(append(data, '\n'))
		}
	})

	mux.HandleFunc("/icons/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/icons/")
		if name == "" || strings.Contains(name, "/") || strings.Contains(name, "..") {
			http.NotFound(w, r)
			return
		}
		contentType := "application/octet-stream"
		switch strings.ToLower(path.Ext(name)) {
		case ".png":
			contentType = "image/png"
		case ".svg":
			contentType = "image/svg+xml"
		}
		serveEmbedded("icons/"+name, contentType)(w, r)
	})
}
