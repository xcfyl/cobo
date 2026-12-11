package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/xcfyl/cobo/internal/agent"
)

var ErrNotFound = errors.New("not found")

type InputError string

func (e InputError) Error() string { return string(e) }

// ProviderCompat declares provider/gateway wire dialect overrides and tool
// exposure policy on top of automatic preset resolution.
type ProviderCompat struct {
	ThinkingFormat       string            `json:"thinkingFormat,omitempty"`       // openai | deepseek | anthropic | disabled
	MaxTokensField       string            `json:"maxTokensField,omitempty"`       // max_tokens | max_completion_tokens
	SystemRole           string            `json:"systemRole,omitempty"`           // system | developer
	SupportsStreamUsage  *bool             `json:"supportsStreamUsage,omitempty"`  // chat-completions stream_options.include_usage
	SupportsCacheControl *bool             `json:"supportsCacheControl,omitempty"` // anthropic cache_control blocks
	SupportsStore        *bool             `json:"supportsStore,omitempty"`        // responses store=false
	ToolStyle            string            `json:"toolStyle,omitempty"`            // "" (auto) | edit | patch | all
	ToolCallCodec        string            `json:"toolCallCodec,omitempty"`        // "" (auto) | none | dsml
	ExtraHeaders         map[string]string `json:"extraHeaders,omitempty"`
}

type Profile struct {
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	Protocol        string          `json:"protocol"`
	URL             string          `json:"url"`
	Model           string          `json:"model"`
	Context         int             `json:"context"`
	Output          int             `json:"output"`
	ReasoningEffort string          `json:"reasoningEffort,omitempty"`
	ThinkingBudget  int             `json:"thinkingBudget,omitempty"`
	Compat          *ProviderCompat `json:"compat,omitempty"`
	HasKey          bool            `json:"hasKey"`
	Credential      string          `json:"-"`
}

// ResolveToolStyle returns the mutually-exclusive file-editing tool surface for
// a model ("edit" for write_file+edit_file, "patch" for apply_patch, or "all"
// when explicitly requested via Compat.ToolStyle).
func ResolveToolStyle(protocol, modelName string, compat *ProviderCompat) string {
	if compat != nil {
		switch strings.ToLower(strings.TrimSpace(compat.ToolStyle)) {
		case "edit", "patch", "all":
			return strings.ToLower(strings.TrimSpace(compat.ToolStyle))
		}
	}
	lower := strings.ToLower(strings.TrimSpace(modelName))
	if idx := strings.LastIndex(lower, "/"); idx >= 0 {
		lower = lower[idx+1:]
	}
	// OpenAI GPT-5+ and Codex models are RL-trained on apply_patch; every other
	// model family edits more reliably with dedicated write_file + edit_file.
	isOpenAIPatchFamily := (strings.Contains(lower, "gpt-5") || strings.Contains(lower, "codex")) &&
		!strings.Contains(lower, "oss") &&
		!strings.Contains(lower, "gpt-4")
	if isOpenAIPatchFamily || (strings.EqualFold(strings.TrimSpace(protocol), "responses") && strings.HasPrefix(lower, "gpt-") && !strings.HasPrefix(lower, "gpt-4") && !strings.Contains(lower, "oss")) {
		return "patch"
	}
	return "edit"
}

type Probe struct {
	Text      bool   `json:"text"`
	Streaming bool   `json:"streaming"`
	Tools     bool   `json:"tools"`
	Detail    string `json:"detail,omitempty"`
}

type Factory interface {
	New(Profile, string) (agent.Model, error)
	List(context.Context, Profile, string) ([]string, error)
}

type Credentials interface {
	Get(string) (string, error)
	Set(string, string) error
}

type Store interface {
	Profiles() ([]Profile, error)
	Profile(string) (Profile, error)
	SaveProfile(Profile) error
}

type Settings interface {
	Setting(string) (string, error)
	SetSetting(string, string) error
}

type Service struct {
	profiles    Store
	settings    Settings
	models      Factory
	credentials Credentials

	secretMu sync.Mutex
	secrets  map[string]string
}

func New(profiles Store, settings Settings, models Factory, credentials Credentials) *Service {
	return &Service{
		profiles:    profiles,
		settings:    settings,
		models:      models,
		credentials: credentials,
	}
}

func (s *Service) Profiles() ([]Profile, string, error) {
	items, err := s.profiles.Profiles()
	if err != nil {
		return nil, "", err
	}
	id, err := s.settings.Setting("defaultProfile")
	return items, id, err
}

func (s *Service) Profile(id string) (Profile, error) {
	return s.profiles.Profile(id)
}

func (s *Service) ResolveProfile(idOrName string) (Profile, error) {
	ref := strings.TrimSpace(idOrName)
	if ref == "" {
		return Profile{}, ErrNotFound
	}
	if p, err := s.profiles.Profile(ref); err == nil {
		return p, nil
	} else if !errors.Is(err, ErrNotFound) {
		return Profile{}, err
	}
	items, err := s.profiles.Profiles()
	if err != nil {
		return Profile{}, err
	}
	for _, p := range items {
		if strings.EqualFold(strings.TrimSpace(p.Name), ref) || strings.EqualFold(strings.TrimSpace(p.Model), ref) {
			return p, nil
		}
	}
	return Profile{}, ErrNotFound
}

func (s *Service) DefaultID() (string, error) {
	return s.settings.Setting("defaultProfile")
}

func (s *Service) SetDefault(id string) error {
	if _, err := s.profiles.Profile(id); err != nil {
		return err
	}
	return s.settings.SetSetting("defaultProfile", id)
}

func normalize(p Profile, needModel bool) (Profile, error) {
	p.Name, p.Model, p.URL = strings.TrimSpace(p.Name), strings.TrimSpace(p.Model), strings.TrimRight(strings.TrimSpace(p.URL), "/")
	if p.Protocol != "chat-completions" && p.Protocol != "responses" && p.Protocol != "anthropic" {
		return p, InputError("select a supported model protocol")
	}
	base, err := url.Parse(p.URL)
	if err != nil || base.Hostname() == "" || (base.Scheme != "https" && base.Scheme != "http") || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return p, InputError("enter an HTTP(S) base URL without credentials, query or fragment")
	}
	if needModel && (p.Name == "" || p.Model == "") {
		return p, InputError("provide a provider name and model ID")
	}
	p.ReasoningEffort = strings.ToLower(strings.TrimSpace(p.ReasoningEffort))
	switch p.ReasoningEffort {
	case "", "off", "low", "medium", "high", "max":
	default:
		return p, InputError("invalid reasoning effort (want off, low, medium, high, or max)")
	}
	if p.ThinkingBudget < 0 || p.ThinkingBudget > 200000 {
		return p, InputError("thinking budget must be between 0 and 200000")
	}
	if p.Compat != nil {
		c := *p.Compat
		c.ThinkingFormat = strings.ToLower(strings.TrimSpace(c.ThinkingFormat))
		switch c.ThinkingFormat {
		case "", "openai", "deepseek", "anthropic", "disabled":
		default:
			return p, InputError("invalid compat.thinkingFormat (want openai, deepseek, anthropic, or disabled)")
		}
		c.MaxTokensField = strings.ToLower(strings.TrimSpace(c.MaxTokensField))
		switch c.MaxTokensField {
		case "", "max_tokens", "max_completion_tokens":
		default:
			return p, InputError("invalid compat.maxTokensField (want max_tokens or max_completion_tokens)")
		}
		c.SystemRole = strings.ToLower(strings.TrimSpace(c.SystemRole))
		switch c.SystemRole {
		case "", "system", "developer":
		default:
			return p, InputError("invalid compat.systemRole (want system or developer)")
		}
		c.ToolStyle = strings.ToLower(strings.TrimSpace(c.ToolStyle))
		switch c.ToolStyle {
		case "", "edit", "patch", "all":
		default:
			return p, InputError("invalid compat.toolStyle (want edit, patch, or all)")
		}
		c.ToolCallCodec = strings.ToLower(strings.TrimSpace(c.ToolCallCodec))
		switch c.ToolCallCodec {
		case "", "none", "dsml":
		default:
			return p, InputError("invalid compat.toolCallCodec (want none or dsml)")
		}
		if len(c.ExtraHeaders) > 0 {
			cleanHeaders := make(map[string]string, len(c.ExtraHeaders))
			for k, v := range c.ExtraHeaders {
				tk := strings.TrimSpace(k)
				if tk == "" || strings.ContainsAny(tk, "\r\n") || strings.ContainsAny(v, "\r\n") {
					return p, InputError("invalid compat.extraHeaders entry")
				}
				cleanHeaders[tk] = strings.TrimSpace(v)
			}
			c.ExtraHeaders = cleanHeaders
		}
		p.Compat = &c
	}
	if p.Context == 0 {
		p.Context = 128000
	}
	if p.Output == 0 {
		p.Output = 16384
		if p.Context >= 4096 && p.Output > p.Context-2048 {
			p.Output = p.Context - 2048
		}
	}
	if p.Context < 4096 || p.Context > 4000000 || p.Output < 128 || p.Output > p.Context-2048 {
		return p, InputError("invalid context or output token budget")
	}
	return p, nil
}

// Credential reads a stored secret at most once per process. Credentials are
// immutable per reference, so the cached value stays valid for the daemon
// lifetime.
func (s *Service) Credential(ref string) (string, error) {
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	if value, ok := s.secrets[ref]; ok {
		return value, nil
	}
	value, err := s.credentials.Get(ref)
	if err != nil {
		return "", err
	}
	if s.secrets == nil {
		s.secrets = make(map[string]string)
	}
	s.secrets[ref] = value
	return value, nil
}

// Open resolves the credential for p and builds an agent.Model instance.
func (s *Service) Open(p Profile) (agent.Model, error) {
	var secret string
	if p.HasKey {
		var err error
		secret, err = s.Credential(p.Credential)
		if err != nil || secret == "" {
			return nil, errors.New("provider credential unavailable; check the provider settings")
		}
	}
	return s.models.New(p, secret)
}

func (s *Service) profileInput(p Profile, key string, clear, resolve bool) (Profile, string, error) {
	p.Credential, p.HasKey = "", false
	if p.ID != "" {
		old, err := s.profiles.Profile(p.ID)
		if err != nil {
			return p, "", err
		}
		if old.Protocol == p.Protocol && old.URL == p.URL && !clear {
			p.Credential, p.HasKey = old.Credential, old.HasKey
			if key == "" && p.HasKey && resolve {
				key, err = s.Credential(p.Credential)
				if err != nil {
					return p, "", fmt.Errorf("read provider credential: %w", err)
				}
			}
		}
	}
	if clear {
		key = ""
	}
	return p, key, nil
}

func (s *Service) SaveProfile(p Profile, key string, clear bool) (Profile, error) {
	p, err := normalize(p, true)
	if err != nil {
		return p, err
	}
	p, key, err = s.profileInput(p, key, clear, false)
	if err != nil {
		return p, err
	}
	if p.ID == "" {
		p.ID = agent.ID()
	}
	if key != "" {
		// A fresh reference allows queued runs to use the credentials they captured.
		ref := agent.ID()
		if err := s.credentials.Set(ref, key); err != nil {
			return p, fmt.Errorf("save provider credential: %w", err)
		}
		p.HasKey, p.Credential = true, ref
	}
	err = s.profiles.SaveProfile(p)
	return p, err
}

func (s *Service) Models(ctx context.Context, p Profile, key string, clear bool) ([]string, error) {
	p, err := normalize(p, false)
	if err != nil {
		return nil, err
	}
	p, key, err = s.profileInput(p, key, clear, true)
	if err != nil {
		return nil, err
	}
	return s.models.List(ctx, p, key)
}

func (s *Service) Probe(ctx context.Context, p Profile, key string, clear bool) (Probe, error) {
	var result Probe
	p, err := normalize(p, true)
	if err != nil {
		return result, err
	}
	p, key, err = s.profileInput(p, key, clear, true)
	if err != nil {
		return result, err
	}
	m, err := s.models.New(p, key)
	if err != nil {
		return result, err
	}
	reply, err := m.Generate(ctx, "Reply with the word OK.", []agent.Message{{Role: "user", Text: "Reply OK."}}, nil, func(f agent.Fragment) { result.Streaming = result.Streaming || f.Text != "" })
	if err != nil {
		return result, err
	}
	result.Text = strings.TrimSpace(reply.Text) != ""
	specs := []agent.Spec{{Name: "connection_test", Description: "A no-op for verifying tool calls.", Schema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)}}
	reply, err = m.Generate(ctx, "Call connection_test with an empty object.", []agent.Message{{Role: "user", Text: "Call connection_test now."}}, specs, nil)
	if err != nil {
		result.Detail = err.Error()
		return result, nil
	}
	for _, c := range reply.Calls {
		result.Tools = result.Tools || c.Name == "connection_test" && json.Valid(c.Args)
	}
	return result, nil
}
