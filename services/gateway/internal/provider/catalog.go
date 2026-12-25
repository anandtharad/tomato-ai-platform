// Package provider knows the upstream LLM providers: what they serve, what it
// costs, and how to speak each one's dialect.
package provider

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"

	"tomato/gateway/internal/llm"
)

//go:embed catalog.json
var defaultCatalog []byte

type Provider struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	BaseURL  string `json:"base_url"`
	KeyEnv   string `json:"key_env"`

	MaxTokensField    string `json:"max_tokens_field"`
	ParallelTools     bool   `json:"parallel_tools"`
	Seed              bool   `json:"seed"`
	MultiChoice       bool   `json:"multi_choice"`
	SchemaNoStream    bool   `json:"schema_no_stream"`
	SchemaNoTools     bool   `json:"schema_no_tools"`
	ThoughtSignatures bool   `json:"thought_signatures"`

	// Backup providers are tried only after every other one, whatever the policy:
	// free tiers would otherwise win "cheapest" and exhaust their tiny quotas.
	Backup bool `json:"backup"`

	Models []*Model `json:"models"`
	key    string
}

type Model struct {
	ID         string  `json:"id"`
	In         float64 `json:"in"`
	Out        float64 `json:"out"`
	CachedIn   float64 `json:"cached"`
	CacheWrite float64 `json:"cache_write"`
	Free       bool    `json:"free"`
	// Above LongOver prompt tokens the whole request is billed at a multiple.
	LongOver int     `json:"long_over"`
	LongInX  float64 `json:"long_in_x"`
	LongOutX float64 `json:"long_out_x"`

	Quality           float64                    `json:"quality"`
	TTFTms            float64                    `json:"ttft_ms"`
	Vision            bool                       `json:"vision"`
	DropSampling      bool                       `json:"drop_sampling"`
	NoForcedTool      bool                       `json:"no_forced_tool"`
	ReasoningHeadroom int                        `json:"reasoning_headroom"`
	Extra             map[string]json.RawMessage `json:"extra"`

	Provider *Provider `json:"-"`
}

func (m *Model) Key() string { return m.Provider.Name + ":" + m.ID }

// CostMicroINR prices usage in millionths of a rupee. tokens × USD-per-million
// is already micro-USD, so only the FX rate remains.
func (m *Model) CostMicroINR(u llm.Usage, fx float64) int64 {
	read, write := u.Cached()
	inX, outX := 1.0, 1.0
	if m.LongOver > 0 && u.PromptTokens > m.LongOver {
		inX, outX = m.LongInX, m.LongOutX
	}
	plain := max(u.PromptTokens-read-write, 0)
	in := float64(plain)*m.In + float64(read)*m.CachedIn + float64(write)*m.CacheWrite
	return int64(math.Ceil((in*inX + float64(u.CompletionTokens)*m.Out*outX) * fx))
}

// BlendedPrice assumes a 3:1 input:output mix, for ranking only.
func (m *Model) BlendedPrice() float64 { return (3*m.In + m.Out) / 4 }

func (m *Model) Supports(r *llm.Request) bool {
	p := m.Provider
	schema := r.ResponseFormat != nil && r.ResponseFormat.Type == "json_schema"
	return (m.Vision || !r.HasImages()) &&
		(p.MultiChoice || r.Choices() == 1) &&
		(!schema || !p.SchemaNoTools || len(r.Tools) == 0)
}

type Catalog struct {
	Providers []*Provider
	Models    []*Model
	Mock      bool
}

// Load reads the catalog and keeps only providers that have a key. With mockURL
// set, every provider is pointed at the mock server instead and no key is used.
func Load(path, mockURL string) (*Catalog, error) {
	raw := defaultCatalog
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	var f struct {
		Providers []*Provider `json:"providers"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	c := &Catalog{Mock: mockURL != ""}
	for _, p := range f.Providers {
		if c.Mock {
			p.BaseURL, p.key = strings.TrimRight(mockURL, "/")+"/"+p.Name+"/v1", "mock"
		} else if p.key = strings.TrimSpace(os.Getenv(p.KeyEnv)); p.key == "" {
			continue
		}
		if p.Protocol != "openai" && p.Protocol != "anthropic" {
			return nil, fmt.Errorf("catalog: provider %s has unknown protocol %q", p.Name, p.Protocol)
		}
		for _, m := range p.Models {
			if !m.Free && (m.In <= 0 || m.Out <= 0) {
				return nil, fmt.Errorf("catalog: %s/%s has no price", p.Name, m.ID)
			}
			m.Provider = p
			c.Models = append(c.Models, m)
		}
		c.Providers = append(c.Providers, p)
	}
	if len(c.Providers) == 0 {
		return nil, fmt.Errorf("no provider configured: set at least one API key, or MOCK_LLM_URL for local development")
	}
	return c, nil
}

func (c *Catalog) Find(id string) *Model {
	for _, m := range c.Models {
		if m.ID == id || m.Key() == id {
			return m
		}
	}
	return nil
}

func (c *Catalog) Names() []string {
	out := make([]string, len(c.Providers))
	for i, p := range c.Providers {
		out[i] = p.Name
	}
	return out
}
