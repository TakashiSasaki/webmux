package skills

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ExtensionID is the official Skills over MCP extension identifier (SEP-2640).
const ExtensionID = "io.modelcontextprotocol/skills"

const defaultSkillTTLMs = 300000

//go:embed skillfiles
var embeddedSkillsFS embed.FS

// ResourceManifestItem represents one file in a skill's resource manifest.
type ResourceManifestItem struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}

// SkillEntry represents a complete skill descriptor returned by skills/list and skills/get.
type SkillEntry struct {
	URI         string                 `json:"uri"`
	Frontmatter map[string]any         `json:"frontmatter"`
	Resources   []ResourceManifestItem `json:"resources"`
}

// ListSkillsParams defines parameters for skills/list.
type ListSkillsParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

// ListSkillsResult defines the response payload for skills/list.
type ListSkillsResult struct {
	mcp.ResultBase
	ResultType string       `json:"resultType"`
	Skills     []SkillEntry `json:"skills"`
	NextCursor string       `json:"nextCursor,omitempty"`
	TTLMs      int          `json:"ttlMs"`
	CacheScope string       `json:"cacheScope"`
}

// GetSkillParams defines parameters for skills/get.
type GetSkillParams struct {
	mcp.ParamsBase
	URI string `json:"uri"`
}

// GetSkillResult defines the response payload for skills/get.
type GetSkillResult struct {
	mcp.ResultBase
	ResultType string     `json:"resultType"`
	Skill      SkillEntry `json:"skill"`
	TTLMs      int        `json:"ttlMs"`
	CacheScope string     `json:"cacheScope"`
}

// ReadDirectoryParams defines parameters for resources/directory/read.
type ReadDirectoryParams struct {
	mcp.ParamsBase
	URI    string `json:"uri"`
	Cursor string `json:"cursor,omitempty"`
}

// DirectoryResourceItem describes a direct child returned by resources/directory/read.
type DirectoryResourceItem struct {
	URI      string `json:"uri"`
	Name     string `json:"name"`
	MIMEType string `json:"mimeType"`
}

// ReadDirectoryResult defines the response payload for resources/directory/read.
type ReadDirectoryResult struct {
	mcp.ResultBase
	ResultType string                  `json:"resultType"`
	Resources  []DirectoryResourceItem `json:"resources"`
	NextCursor string                  `json:"nextCursor,omitempty"`
	TTLMs      int                     `json:"ttlMs"`
	CacheScope string                  `json:"cacheScope"`
}

type skillFile struct {
	uri      string
	name     string
	mimeType string
	content  string
	digest   string
	size     int
}

// Registry holds embedded skills, their file manifests, and directory trees.
type Registry struct {
	skillsOrdered []SkillEntry
	skillsByURI   map[string]SkillEntry
	filesByURI    map[string]skillFile
	dirsByURI     map[string][]DirectoryResourceItem
}

// LoadEmbedded loads all embedded skills under skillfiles/<skill-name>/.
func LoadEmbedded() (*Registry, error) {
	reg := &Registry{
		skillsByURI: make(map[string]SkillEntry),
		filesByURI:  make(map[string]skillFile),
		dirsByURI:   make(map[string][]DirectoryResourceItem),
	}

	topEntries, err := fs.ReadDir(embeddedSkillsFS, "skillfiles")
	if err != nil {
		return nil, fmt.Errorf("read embedded skillfiles root: %w", err)
	}

	dirChildrenSet := make(map[string]map[string]DirectoryResourceItem)
	addDirChild := func(parentURI string, item DirectoryResourceItem) {
		if dirChildrenSet[parentURI] == nil {
			dirChildrenSet[parentURI] = make(map[string]DirectoryResourceItem)
		}
		dirChildrenSet[parentURI][item.URI] = item
	}

	for _, entry := range topEntries {
		if !entry.IsDir() {
			continue
		}
		skillDirName := entry.Name()
		rootPath := path.Join("skillfiles", skillDirName)
		skillRootURI := "skill://" + skillDirName

		var manifest []ResourceManifestItem
		var frontmatter map[string]any
		var skillMainURI string

		err := fs.WalkDir(embeddedSkillsFS, rootPath, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel := strings.TrimPrefix(p, rootPath)
			rel = strings.TrimPrefix(rel, "/")
			if rel == "" {
				return nil
			}

			itemURI := skillRootURI + "/" + rel
			parentRel := path.Dir(rel)
			parentURI := skillRootURI
			if parentRel != "." && parentRel != "" {
				parentURI = skillRootURI + "/" + parentRel
			}

			if d.IsDir() {
				addDirChild(parentURI, DirectoryResourceItem{
					URI:      itemURI,
					Name:     d.Name(),
					MIMEType: "inode/directory",
				})
				if dirChildrenSet[itemURI] == nil {
					dirChildrenSet[itemURI] = make(map[string]DirectoryResourceItem)
				}
				return nil
			}

			raw, err := fs.ReadFile(embeddedSkillsFS, p)
			if err != nil {
				return fmt.Errorf("read %s: %w", p, err)
			}
			sum := sha256.Sum256(raw)
			digest := "sha256:" + hex.EncodeToString(sum[:])
			mimeType := detectMIMEType(d.Name())

			sf := skillFile{
				uri:      itemURI,
				name:     d.Name(),
				mimeType: mimeType,
				content:  string(raw),
				digest:   digest,
				size:     len(raw),
			}
			reg.filesByURI[itemURI] = sf
			manifest = append(manifest, ResourceManifestItem{
				URI:    itemURI,
				Digest: digest,
				Size:   len(raw),
			})
			addDirChild(parentURI, DirectoryResourceItem{
				URI:      itemURI,
				Name:     d.Name(),
				MIMEType: mimeType,
			})

			if rel == "SKILL.md" {
				fm, err := parseYAMLFrontmatter(string(raw))
				if err != nil {
					return fmt.Errorf("parse %s frontmatter: %w", p, err)
				}
				if fm["name"] != skillDirName {
					return fmt.Errorf("skill %s frontmatter name %v must match directory %q", p, fm["name"], skillDirName)
				}
				frontmatter = fm
				skillMainURI = itemURI
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if skillMainURI == "" {
			return nil, fmt.Errorf("skill directory %q missing SKILL.md", skillDirName)
		}

		sort.Slice(manifest, func(i, j int) bool {
			if manifest[i].URI == skillMainURI {
				return true
			}
			if manifest[j].URI == skillMainURI {
				return false
			}
			return manifest[i].URI < manifest[j].URI
		})

		se := SkillEntry{
			URI:         skillMainURI,
			Frontmatter: frontmatter,
			Resources:   manifest,
		}
		reg.skillsOrdered = append(reg.skillsOrdered, se)
		reg.skillsByURI[skillMainURI] = se
	}

	sort.Slice(reg.skillsOrdered, func(i, j int) bool {
		return reg.skillsOrdered[i].URI < reg.skillsOrdered[j].URI
	})

	for dirURI, childrenMap := range dirChildrenSet {
		children := make([]DirectoryResourceItem, 0, len(childrenMap))
		for _, ch := range childrenMap {
			children = append(children, ch)
		}
		sort.Slice(children, func(i, j int) bool {
			return children[i].URI < children[j].URI
		})
		reg.dirsByURI[dirURI] = children
	}

	return reg, nil
}

// ConfigureCapabilities adds the resources capability and Skills over MCP extension declaration.
func ConfigureCapabilities(caps *mcp.ServerCapabilities) {
	if caps.Resources == nil {
		caps.Resources = &mcp.ResourceCapabilities{}
	}
	caps.AddExtension(ExtensionID, map[string]any{
		"directoryRead": true,
	})
}

// Register attaches skill resources and SEP-2640 RPC methods (skills/list, skills/get,
// resources/directory/read) to the given MCP server.
func (r *Registry) Register(s *mcp.Server) error {
	fileURIs := make([]string, 0, len(r.filesByURI))
	for u := range r.filesByURI {
		fileURIs = append(fileURIs, u)
	}
	sort.Strings(fileURIs)

	for _, u := range fileURIs {
		sf := r.filesByURI[u]
		s.AddResource(&mcp.Resource{
			URI:         sf.uri,
			Name:        sf.name,
			Description: fmt.Sprintf("Skill resource %s", sf.uri),
			MIMEType:    sf.mimeType,
		}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			f, ok := r.filesByURI[req.Params.URI]
			if !ok {
				return nil, mcp.ResourceNotFoundError(req.Params.URI)
			}
			return &mcp.ReadResourceResult{
				Cacheable: mcp.Cacheable{
					TTLMs:      defaultSkillTTLMs,
					CacheScope: "public",
				},
				Contents: []*mcp.ResourceContents{
					{
						URI:      f.uri,
						MIMEType: f.mimeType,
						Text:     f.content,
					},
				},
			}, nil
		})
	}

	if err := mcp.AddReceivingCustomMethod(s, "skills/list", func(_ context.Context, _ *mcp.ServerSession, params *ListSkillsParams) (*ListSkillsResult, error) {
		if params != nil && params.Cursor != "" {
			return nil, &jsonrpc.Error{
				Code:    jsonrpc.CodeInvalidParams,
				Message: fmt.Sprintf("unknown pagination cursor %q", params.Cursor),
			}
		}
		out := make([]SkillEntry, len(r.skillsOrdered))
		copy(out, r.skillsOrdered)
		return &ListSkillsResult{
			ResultType: "complete",
			Skills:     out,
			TTLMs:      defaultSkillTTLMs,
			CacheScope: "public",
		}, nil
	}); err != nil {
		return err
	}

	if err := mcp.AddReceivingCustomMethod(s, "skills/get", func(_ context.Context, _ *mcp.ServerSession, params *GetSkillParams) (*GetSkillResult, error) {
		if params == nil || strings.TrimSpace(params.URI) == "" {
			return nil, &jsonrpc.Error{
				Code:    jsonrpc.CodeInvalidParams,
				Message: "missing required parameter: uri",
			}
		}
		entry, ok := r.skillsByURI[params.URI]
		if !ok {
			return nil, &jsonrpc.Error{
				Code:    jsonrpc.CodeInvalidParams,
				Message: fmt.Sprintf("unknown skill URI %q", params.URI),
			}
		}
		return &GetSkillResult{
			ResultType: "complete",
			Skill:      entry,
			TTLMs:      defaultSkillTTLMs,
			CacheScope: "public",
		}, nil
	}); err != nil {
		return err
	}

	if err := mcp.AddReceivingCustomMethod(s, "resources/directory/read", func(_ context.Context, _ *mcp.ServerSession, params *ReadDirectoryParams) (*ReadDirectoryResult, error) {
		if params == nil || strings.TrimSpace(params.URI) == "" {
			return nil, &jsonrpc.Error{
				Code:    jsonrpc.CodeInvalidParams,
				Message: "missing required parameter: uri",
			}
		}
		if strings.HasSuffix(params.URI, "/") {
			return nil, &jsonrpc.Error{
				Code:    jsonrpc.CodeInvalidParams,
				Message: fmt.Sprintf("directory URI %q must not have a trailing slash", params.URI),
			}
		}
		if params.Cursor != "" {
			return nil, &jsonrpc.Error{
				Code:    jsonrpc.CodeInvalidParams,
				Message: fmt.Sprintf("unknown pagination cursor %q", params.Cursor),
			}
		}
		children, ok := r.dirsByURI[params.URI]
		if !ok {
			return nil, &jsonrpc.Error{
				Code:    jsonrpc.CodeInvalidParams,
				Message: fmt.Sprintf("unknown directory URI %q", params.URI),
			}
		}
		out := make([]DirectoryResourceItem, len(children))
		copy(out, children)
		return &ReadDirectoryResult{
			ResultType: "complete",
			Resources:  out,
			TTLMs:      defaultSkillTTLMs,
			CacheScope: "public",
		}, nil
	}); err != nil {
		return err
	}

	return nil
}

func detectMIMEType(filename string) string {
	switch strings.ToLower(path.Ext(filename)) {
	case ".md":
		return "text/markdown"
	case ".json":
		return "application/json"
	case ".yaml", ".yml":
		return "application/yaml"
	default:
		return "text/plain"
	}
}

func parseYAMLFrontmatter(doc string) (map[string]any, error) {
	normalized := strings.ReplaceAll(doc, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return nil, fmt.Errorf("SKILL.md must start with YAML frontmatter delimiter ---")
	}
	rest := normalized[4:]
	endIdx := strings.Index(rest, "\n---\n")
	if endIdx < 0 {
		return nil, fmt.Errorf("SKILL.md missing closing YAML frontmatter delimiter ---")
	}
	block := rest[:endIdx]
	fm := make(map[string]any)
	for _, line := range strings.Split(block, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		val := strings.TrimSpace(line[colon+1:])
		val = strings.Trim(val, `"'`)
		fm[key] = val
	}
	if fm["name"] == "" || fm["description"] == "" {
		return nil, fmt.Errorf("SKILL.md frontmatter requires non-empty name and description")
	}
	return fm, nil
}
