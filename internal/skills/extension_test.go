package skills_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TakashiSasaki/webmux/internal/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newTestSkillsHTTPServer(t *testing.T) *httptest.Server {
	t.Helper()
	reg, err := skills.LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}

	buildServer := func() *mcp.Server {
		caps := &mcp.ServerCapabilities{
			Resources: &mcp.ResourceCapabilities{},
		}
		skills.ConfigureCapabilities(caps)
		s := mcp.NewServer(&mcp.Implementation{
			Name:    "webmux-test",
			Version: "v0.1.0",
		}, &mcp.ServerOptions{
			Capabilities: caps,
		})
		if err := reg.Register(s); err != nil {
			t.Fatalf("reg.Register: %v", err)
		}
		return s
	}

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return buildServer()
	}, &mcp.StreamableHTTPOptions{Stateless: true})
	return httptest.NewServer(handler)
}

func postJSONRPC(t *testing.T, url string, method string, params map[string]any) (int, map[string]any) {
	t.Helper()
	reqBody := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("http post %s: %v", method, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	// Streamable HTTP may return SSE ("data: {...}") or plain JSON.
	payload := bytes.TrimSpace(body)
	for _, line := range bytes.Split(payload, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if bytes.HasPrefix(line, []byte("data:")) {
			payload = bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
			break
		}
	}

	var out map[string]any
	if err := json.Unmarshal(payload, &out); err != nil {
		t.Fatalf("unmarshal response (%s): %v\nraw: %s", method, err, string(body))
	}
	return resp.StatusCode, out
}

func TestSkillsOverMCPExtension(t *testing.T) {
	ts := newTestSkillsHTTPServer(t)
	defer ts.Close()

	// 1. Verify initialize capability declares resources + io.modelcontextprotocol/skills.
	_, initResp := postJSONRPC(t, ts.URL, "initialize", map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test", "version": "0.1"},
	})
	resObj, _ := initResp["result"].(map[string]any)
	caps, _ := resObj["capabilities"].(map[string]any)
	exts, _ := caps["extensions"].(map[string]any)
	skillExt, ok := exts[skills.ExtensionID].(map[string]any)
	if !ok || skillExt["directoryRead"] != true {
		t.Fatalf("expected extension %s with directoryRead=true, got: %#v", skills.ExtensionID, caps)
	}

	// 2. Verify skills/list manifest and SHA-256 integrity against resources/read.
	_, listResp := postJSONRPC(t, ts.URL, "skills/list", map[string]any{})
	listRes, ok := listResp["result"].(map[string]any)
	if !ok {
		t.Fatalf("skills/list unexpected response: %#v", listResp)
	}
	if listRes["resultType"] != "complete" || listRes["cacheScope"] != "public" {
		t.Fatalf("skills/list missing resultType/cacheScope: %#v", listRes)
	}
	skillArr, _ := listRes["skills"].([]any)
	if len(skillArr) != 1 {
		t.Fatalf("expected 1 skill, got %d", len(skillArr))
	}
	entry, _ := skillArr[0].(map[string]any)
	if entry["uri"] != "skill://webmux/SKILL.md" {
		t.Fatalf("unexpected skill URI: %v", entry["uri"])
	}
	fm, _ := entry["frontmatter"].(map[string]any)
	if fm["name"] != "webmux" {
		t.Fatalf("unexpected frontmatter name: %v", fm["name"])
	}

	manifest, _ := entry["resources"].([]any)
	if len(manifest) < 2 {
		t.Fatalf("expected at least 2 manifest resources, got %d", len(manifest))
	}
	for _, item := range manifest {
		m, _ := item.(map[string]any)
		u, _ := m["uri"].(string)
		wantDigest, _ := m["digest"].(string)
		wantSize := int(m["size"].(float64))

		_, readResp := postJSONRPC(t, ts.URL, "resources/read", map[string]any{"uri": u})
		readRes, _ := readResp["result"].(map[string]any)
		contents, _ := readRes["contents"].([]any)
		if len(contents) != 1 {
			t.Fatalf("resources/read(%s) expected 1 content item, got %#v", u, readResp)
		}
		c0, _ := contents[0].(map[string]any)
		text, _ := c0["text"].(string)
		if len(text) != wantSize {
			t.Fatalf("size mismatch for %s: got %d, want %d", u, len(text), wantSize)
		}
		sum := sha256.Sum256([]byte(text))
		gotDigest := "sha256:" + hex.EncodeToString(sum[:])
		if gotDigest != wantDigest {
			t.Fatalf("digest mismatch for %s: got %s, want %s", u, gotDigest, wantDigest)
		}
	}

	// 3. Verify skills/get success and -32602 error on unknown URI.
	_, getResp := postJSONRPC(t, ts.URL, "skills/get", map[string]any{"uri": "skill://webmux/SKILL.md"})
	getRes, ok := getResp["result"].(map[string]any)
	if !ok || getRes["resultType"] != "complete" {
		t.Fatalf("skills/get failed: %#v", getResp)
	}
	_, badGetResp := postJSONRPC(t, ts.URL, "skills/get", map[string]any{"uri": "skill://nonexistent/SKILL.md"})
	errObj, ok := badGetResp["error"].(map[string]any)
	if !ok || int(errObj["code"].(float64)) != -32602 {
		t.Fatalf("expected -32602 for unknown skill URI, got: %#v", badGetResp)
	}

	// 4. Verify resources/directory/read on skill root and references subdir, and reject trailing slash.
	_, dirResp := postJSONRPC(t, ts.URL, "resources/directory/read", map[string]any{"uri": "skill://webmux"})
	dirRes, ok := dirResp["result"].(map[string]any)
	if !ok || dirRes["resultType"] != "complete" {
		t.Fatalf("resources/directory/read failed: %#v", dirResp)
	}
	children, _ := dirRes["resources"].([]any)
	if len(children) != 2 {
		t.Fatalf("expected 2 direct children in skill://webmux, got %#v", children)
	}

	_, slashResp := postJSONRPC(t, ts.URL, "resources/directory/read", map[string]any{"uri": "skill://webmux/"})
	slashErr, ok := slashResp["error"].(map[string]any)
	if !ok || int(slashErr["code"].(float64)) != -32602 {
		t.Fatalf("expected -32602 for trailing-slash directory URI, got: %#v", slashResp)
	}
}
