package developmentautomation

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"gopkg.in/yaml.v3"
)

// AutomationConfig contains locations and public authority references only.
// Signer secrets and forge credentials are deliberately not representable.
type AutomationConfig struct {
	ManifestRepository  string          `json:"manifest_repository" yaml:"manifest_repository"`
	Relays              []string        `json:"relays" yaml:"relays"`
	Coordinator         string          `json:"coordinator" yaml:"coordinator"`
	LocalIndexPath      string          `json:"local_index_path" yaml:"local_index_path"`
	OperationalDBPath   string          `json:"operational_db_path" yaml:"operational_db_path"`
	AutomationPrincipal string          `json:"automation_principal" yaml:"automation_principal"`
	GrantReference      string          `json:"grant_reference" yaml:"grant_reference"`
	SourceBindings      []SourceBinding `json:"source_bindings" yaml:"source_bindings"`
	Rules               []RuleConfig    `json:"rules" yaml:"rules"`
}

type SourceBinding struct {
	Name      string `json:"name" yaml:"name"`
	Source    string `json:"source" yaml:"source"`
	Reference string `json:"reference" yaml:"reference"`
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
	bindings := map[string]struct{}{}
	for i := range c.SourceBindings {
		binding := &c.SourceBindings[i]
		binding.Name, binding.Source, binding.Reference = strings.TrimSpace(binding.Name), strings.TrimSpace(binding.Source), strings.TrimSpace(binding.Reference)
		if binding.Name == "" || binding.Source == "" || binding.Reference == "" {
			return errors.New("source binding name, source, and reference are required")
		}
		if _, duplicate := bindings[binding.Name]; duplicate {
			return fmt.Errorf("duplicate source binding %q", binding.Name)
		}
		bindings[binding.Name] = struct{}{}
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
	if len(c.SourceBindings) == 0 || len(c.Rules) == 0 {
		return errors.New("at least one source binding and rule are required")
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
