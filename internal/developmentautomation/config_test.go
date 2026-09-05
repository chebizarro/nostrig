package developmentautomation

import (
	"strings"
	"testing"
)

func validConfigYAML() string {
	return `
manifest_repository: repo
relays: [wss://relay.example]
coordinator: ` + testPrincipal + `
local_index_path: index.sqlite
operational_db_path: automation.sqlite
automation_principal: ` + testPrincipal + `
grant_reference: grant
source_bindings:
  - {name: source, source: ci, reference: repo}
rules:
  - {name: rule, source_binding: source, cli_operation: task-close, method: task/close}
`
}

func TestConfigContainsNoSignerSecretOrForgeToken(t *testing.T) {
	for name, field := range map[string]string{"signer secret": "signer_secret: nope\n", "forge token": "forge_token: nope\n", "private key": "private_key: nope\n"} {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeConfig([]byte(validConfigYAML() + field))
			if err == nil || !strings.Contains(err.Error(), "field") {
				t.Fatalf("unknown secret field err=%v", err)
			}
		})
	}
}

func TestConfigRejectsCredentialsInsideRuleConfig(t *testing.T) {
	config := strings.Replace(validConfigYAML(), "method: task/close}", "method: task/close, config: {forge_token: nope}}", 1)
	if _, err := DecodeConfig([]byte(config)); err == nil {
		t.Fatal("nested forge token was accepted")
	}
}

func TestConfigRequiresRegisteredMethodPair(t *testing.T) {
	config := strings.Replace(validConfigYAML(), "method: task/close", "method: automation/do", 1)
	if _, err := DecodeConfig([]byte(config)); err == nil {
		t.Fatal("automation-specific method was accepted")
	}
}
