package developmentautomation

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/reconcile"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"gopkg.in/yaml.v3"
)

// AutomationConfig contains locations and public authority references only.
// Signer secrets and forge credentials are deliberately not representable.
type AutomationConfig struct {
	ManifestRepository  string                  `json:"manifest_repository" yaml:"manifest_repository"`
	Relays              []string                `json:"relays" yaml:"relays"`
	Coordinator         string                  `json:"coordinator" yaml:"coordinator"`
	LocalIndexPath      string                  `json:"local_index_path" yaml:"local_index_path"`
	OperationalDBPath   string                  `json:"operational_db_path" yaml:"operational_db_path"`
	AutomationPrincipal string                  `json:"automation_principal" yaml:"automation_principal"`
	GrantReference      string                  `json:"grant_reference" yaml:"grant_reference"`
	SourceBindings      []SourceBinding         `json:"source_bindings" yaml:"source_bindings"`
	RepositoryBindings  []RepositoryBinding     `json:"repository_bindings,omitempty" yaml:"repository_bindings,omitempty"`
	Rules               []RuleConfig            `json:"rules" yaml:"rules"`
	MagicWords          MagicWordsConfig        `json:"magic_words" yaml:"magic_words"`
	CIRules             []CITransitionRule      `json:"ci_rules,omitempty" yaml:"ci_rules,omitempty"`
	ParentSuggestions   ParentSuggestionsConfig `json:"parent_suggestions" yaml:"parent_suggestions"`
	Routing             RoutingConfig           `json:"routing" yaml:"routing"`
	Webhooks            WebhookConfig           `json:"webhooks,omitempty" yaml:"webhooks,omitempty"`
}

type WebhookConfig struct {
	Listen        string           `json:"listen,omitempty" yaml:"listen,omitempty"`
	AllowExternal bool             `json:"allow_external,omitempty" yaml:"allow_external,omitempty"`
	MinInterval   string           `json:"min_interval,omitempty" yaml:"min_interval,omitempty"`
	MaxBodyBytes  int64            `json:"max_body_bytes,omitempty" yaml:"max_body_bytes,omitempty"`
	Bindings      []WebhookBinding `json:"bindings,omitempty" yaml:"bindings,omitempty"`
}

type WebhookBinding struct {
	Provider          string `json:"provider" yaml:"provider"`
	RepositoryBinding string `json:"repository_binding" yaml:"repository_binding"`
	SecretFile        string `json:"secret_file" yaml:"secret_file"`
}

func (c WebhookConfig) CoalesceInterval() (time.Duration, error) {
	if strings.TrimSpace(c.MinInterval) == "" {
		return time.Second, nil
	}
	return time.ParseDuration(c.MinInterval)
}

type SourceBinding struct {
	Name      string `json:"name" yaml:"name"`
	Source    string `json:"source" yaml:"source"`
	Reference string `json:"reference" yaml:"reference"`
}

type RepositoryBinding struct {
	Name            string   `json:"name" yaml:"name"`
	ForgeOrigin     string   `json:"forge_origin" yaml:"forge_origin"`
	ForgeOwner      string   `json:"forge_owner" yaml:"forge_owner"`
	ForgeRepository string   `json:"forge_repository" yaml:"forge_repository"`
	NIP34Coordinate string   `json:"nip34_coordinate" yaml:"nip34_coordinate"`
	CloneURLs       []string `json:"clone_urls" yaml:"clone_urls"`
	TokenFile       string   `json:"token_file,omitempty" yaml:"token_file,omitempty"`
	WriteEnabled    bool     `json:"write_enabled,omitempty" yaml:"write_enabled,omitempty"`
	DefaultBranch   string   `json:"default_branch" yaml:"default_branch"`
	PollingInterval string   `json:"polling_interval" yaml:"polling_interval"`
}

func (b RepositoryBinding) PollInterval() (time.Duration, error) {
	return time.ParseDuration(b.PollingInterval)
}

type RuleConfig struct {
	Name          string         `json:"name" yaml:"name"`
	SourceBinding string         `json:"source_binding" yaml:"source_binding"`
	CLIOperation  string         `json:"cli_operation" yaml:"cli_operation"`
	Method        string         `json:"method" yaml:"method"`
	Config        map[string]any `json:"config,omitempty" yaml:"config,omitempty"`
}

// DecodeConfig strictly decodes one YAML/JSON document and validates it.
func DecodeConfig(data []byte) (AutomationConfig, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var config AutomationConfig
	if err := decoder.Decode(&config); err != nil {
		return AutomationConfig{}, fmt.Errorf("decode automation config: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return AutomationConfig{}, errors.New("automation config contains multiple documents")
		}
		return AutomationConfig{}, fmt.Errorf("decode trailing automation config: %w", err)
	}
	if err := config.Validate(); err != nil {
		return AutomationConfig{}, err
	}
	return config, nil
}

func (c *AutomationConfig) Validate() error {
	if c == nil {
		return errors.New("automation config is required")
	}
	c.ManifestRepository = strings.TrimSpace(c.ManifestRepository)
	c.Coordinator = strings.ToLower(strings.TrimSpace(c.Coordinator))
	c.LocalIndexPath = strings.TrimSpace(c.LocalIndexPath)
	c.OperationalDBPath = strings.TrimSpace(c.OperationalDBPath)
	c.AutomationPrincipal = strings.ToLower(strings.TrimSpace(c.AutomationPrincipal))
	c.GrantReference = strings.TrimSpace(c.GrantReference)
	switch {
	case c.ManifestRepository == "":
		return errors.New("manifest_repository is required")
	case c.LocalIndexPath == "":
		return errors.New("local_index_path is required")
	case c.OperationalDBPath == "":
		return errors.New("operational_db_path is required")
	case c.GrantReference == "":
		return errors.New("grant_reference is required")
	}
	if _, err := gonostr.PubKeyFromHex(c.Coordinator); err != nil {
		return fmt.Errorf("coordinator must be a public key: %w", err)
	}
	if _, err := gonostr.PubKeyFromHex(c.AutomationPrincipal); err != nil {
		return fmt.Errorf("automation_principal must be a public key: %w", err)
	}
	if len(c.Relays) == 0 {
		return errors.New("at least one relay is required")
	}
	seenRelays := map[string]struct{}{}
	for i, relay := range c.Relays {
		relay = strings.TrimSpace(relay)
		u, err := url.Parse(relay)
		if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Host == "" {
			return fmt.Errorf("relay %q must be a ws or wss URL", relay)
		}
		if _, duplicate := seenRelays[relay]; duplicate {
			return fmt.Errorf("duplicate relay %q", relay)
		}
		seenRelays[relay] = struct{}{}
		c.Relays[i] = relay
	}
	repositories := map[string]struct{}{}
	for i := range c.RepositoryBindings {
		binding := &c.RepositoryBindings[i]
		binding.Name = strings.TrimSpace(binding.Name)
		binding.ForgeOrigin = strings.TrimSpace(binding.ForgeOrigin)
		binding.ForgeOwner = strings.TrimSpace(binding.ForgeOwner)
		binding.ForgeRepository = strings.TrimSpace(binding.ForgeRepository)
		binding.NIP34Coordinate = strings.TrimSpace(binding.NIP34Coordinate)
		binding.TokenFile = strings.TrimSpace(binding.TokenFile)
		binding.DefaultBranch = strings.TrimSpace(binding.DefaultBranch)
		binding.PollingInterval = strings.TrimSpace(binding.PollingInterval)
		if binding.Name == "" || binding.ForgeOrigin == "" || binding.ForgeOwner == "" || binding.ForgeRepository == "" || binding.NIP34Coordinate == "" || binding.DefaultBranch == "" || binding.PollingInterval == "" {
			return errors.New("repository binding name, forge identity, NIP-34 coordinate, default branch, and polling interval are required")
		}
		if _, duplicate := repositories[binding.Name]; duplicate {
			return fmt.Errorf("duplicate repository binding %q", binding.Name)
		}
		link, err := reconcile.CanonicalRepositoryLink(binding.ForgeOrigin, binding.ForgeOwner, binding.ForgeRepository)
		if err != nil {
			return fmt.Errorf("repository binding %q: %w", binding.Name, err)
		}
		binding.ForgeOrigin, binding.ForgeOwner, binding.ForgeRepository = link.BaseURL, link.Owner, link.Repo
		if _, err := nip34.ParseRepositoryAddress(binding.NIP34Coordinate); err != nil {
			return fmt.Errorf("repository binding %q: %w", binding.Name, err)
		}
		interval, err := binding.PollInterval()
		if err != nil || interval <= 0 {
			return fmt.Errorf("repository binding %q has invalid polling_interval", binding.Name)
		}
		seenClones := map[string]struct{}{}
		for j, clone := range binding.CloneURLs {
			clone = strings.TrimSpace(clone)
			if clone == "" {
				return fmt.Errorf("repository binding %q has empty clone URL", binding.Name)
			}
			if _, ok := seenClones[clone]; ok {
				return fmt.Errorf("repository binding %q has duplicate clone URL", binding.Name)
			}
			seenClones[clone] = struct{}{}
			binding.CloneURLs[j] = clone
		}
		if len(binding.CloneURLs) == 0 {
			return fmt.Errorf("repository binding %q requires clone_urls", binding.Name)
		}
		if binding.WriteEnabled && binding.TokenFile == "" {
			return fmt.Errorf("write-enabled repository binding %q requires an owner-only token_file", binding.Name)
		}
		repositories[binding.Name] = struct{}{}
	}
	bindings := map[string]struct{}{}
	forgeSources := map[string]bool{}
	for i := range c.SourceBindings {
		binding := &c.SourceBindings[i]
		binding.Name, binding.Source, binding.Reference = strings.TrimSpace(binding.Name), strings.TrimSpace(binding.Source), strings.TrimSpace(binding.Reference)
		if binding.Name == "" || binding.Source == "" || binding.Reference == "" {
			return errors.New("source binding name, source, and reference are required")
		}
		if _, duplicate := bindings[binding.Name]; duplicate {
			return fmt.Errorf("duplicate source binding %q", binding.Name)
		}
		if binding.Source == "gitea" || binding.Source == "github" || binding.Source == "gitlab" || binding.Source == "nip34" {
			if _, ok := repositories[binding.Reference]; !ok {
				return fmt.Errorf("source binding %q references unknown repository binding %q", binding.Name, binding.Reference)
			}
		}
		if binding.Source == "gitea" || binding.Source == "github" || binding.Source == "gitlab" {
			forgeSources[binding.Reference] = true
		}
		if binding.Source == "github" || binding.Source == "gitlab" {
			for _, repository := range c.RepositoryBindings {
				if repository.Name == binding.Reference && repository.TokenFile == "" {
					provider := "GitHub"
					if binding.Source == "gitlab" {
						provider = "GitLab"
					}
					return fmt.Errorf("%s source binding %q requires an owner-only token_file", provider, binding.Name)
				}
			}
		}
		bindings[binding.Name] = struct{}{}
	}
	for _, repository := range c.RepositoryBindings {
		if repository.WriteEnabled && !forgeSources[repository.Name] {
			return fmt.Errorf("write-enabled repository binding %q requires a Gitea, GitHub, or GitLab source", repository.Name)
		}
	}
	c.Webhooks.Listen = strings.TrimSpace(c.Webhooks.Listen)
	c.Webhooks.MinInterval = strings.TrimSpace(c.Webhooks.MinInterval)
	if c.Webhooks.Listen != "" {
		if err := ValidateWebhookListen(c.Webhooks.Listen, c.Webhooks.AllowExternal); err != nil {
			return err
		}
		if len(c.Webhooks.Bindings) == 0 {
			return errors.New("webhook listen requires configured webhook bindings")
		}
	}
	if len(c.Webhooks.Bindings) != 0 {
		interval, err := c.Webhooks.CoalesceInterval()
		if err != nil || interval <= 0 {
			return errors.New("webhook min_interval must be positive")
		}
		if c.Webhooks.MaxBodyBytes < 0 || c.Webhooks.MaxBodyBytes > MaximumWebhookBodyLimit {
			return errors.New("webhook max_body_bytes is invalid")
		}
		seenWebhooks := map[string]struct{}{}
		for i := range c.Webhooks.Bindings {
			webhook := &c.Webhooks.Bindings[i]
			webhook.Provider = strings.ToLower(strings.TrimSpace(webhook.Provider))
			webhook.RepositoryBinding = strings.TrimSpace(webhook.RepositoryBinding)
			webhook.SecretFile = strings.TrimSpace(webhook.SecretFile)
			if webhook.Provider != "gitea" && webhook.Provider != "github" && webhook.Provider != "gitlab" {
				return fmt.Errorf("unsupported webhook provider %q", webhook.Provider)
			}
			if webhook.RepositoryBinding == "" || webhook.SecretFile == "" {
				return errors.New("webhook repository_binding and secret_file are required")
			}
			key := webhook.Provider + "\x00" + webhook.RepositoryBinding
			if _, duplicate := seenWebhooks[key]; duplicate {
				return errors.New("duplicate webhook provider and repository binding")
			}
			seenWebhooks[key] = struct{}{}
			matched := false
			for _, source := range c.SourceBindings {
				if source.Source == webhook.Provider && source.Reference == webhook.RepositoryBinding {
					matched = true
					break
				}
			}
			if !matched {
				return fmt.Errorf("webhook %s/%s has no configured observation source", webhook.Provider, webhook.RepositoryBinding)
			}
		}
	}
	seenRules := map[string]struct{}{}
	descriptors := taskfabric.MethodDescriptors()
	for i := range c.Rules {
		rule := &c.Rules[i]
		rule.Name, rule.SourceBinding = strings.TrimSpace(rule.Name), strings.TrimSpace(rule.SourceBinding)
		rule.CLIOperation, rule.Method = strings.TrimSpace(rule.CLIOperation), strings.TrimSpace(rule.Method)
		if rule.Name == "" || rule.SourceBinding == "" || rule.CLIOperation == "" || rule.Method == "" {
			return errors.New("rule name, source_binding, cli_operation, and method are required")
		}
		if _, duplicate := seenRules[rule.Name]; duplicate {
			return fmt.Errorf("duplicate rule %q", rule.Name)
		}
		seenRules[rule.Name] = struct{}{}
		if _, ok := bindings[rule.SourceBinding]; !ok {
			return fmt.Errorf("rule %q references unknown source binding %q", rule.Name, rule.SourceBinding)
		}
		found := false
		for _, descriptor := range descriptors {
			if descriptor.Name == rule.Method && descriptor.CLIOperation == rule.CLIOperation && descriptor.Mutation != taskfabric.MutationNone {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("rule %q does not name a registered mutation method and CLI operation", rule.Name)
		}
		if key := forbiddenConfigKey(rule.Config); key != "" {
			return fmt.Errorf("rule %q config must not contain credential field %q", rule.Name, key)
		}
	}
	if len(c.SourceBindings) == 0 || len(c.Rules) == 0 && !c.MagicWords.Enabled && len(c.CIRules) == 0 && !c.ParentSuggestions.Enabled && !c.Routing.Enabled {
		return errors.New("at least one source binding and automation rule are required")
	}
	if err := c.MagicWords.validate(); err != nil {
		return err
	}
	for i := range c.CIRules {
		if err := c.CIRules[i].validate(); err != nil {
			return fmt.Errorf("ci_rules[%d]: %w", i, err)
		}
	}
	sort.Strings(c.Relays)
	return nil
}

func forbiddenConfigKey(value any) string {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			lower := strings.ToLower(strings.TrimSpace(key))
			if strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "private_key") || strings.Contains(lower, "signer") {
				return key
			}
			if found := forbiddenConfigKey(child); found != "" {
				return found
			}
		}
	case []any:
		for _, child := range typed {
			if found := forbiddenConfigKey(child); found != "" {
				return found
			}
		}
	}
	return ""
}
