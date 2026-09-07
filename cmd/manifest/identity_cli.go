package main

import (
	"bytes"
	"encoding/json"
	gonostr "fiatjaf.com/nostr"
	"fmt"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/spf13/cobra"
	"io"
	"strings"
	"time"
)

const identityResultSchema = "manifest.identity-command-result.v1"

func newIdentityCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "identity", Short: "Manage external identity identification bindings"}
	cmd.PersistentFlags().Bool("json", false, "Emit stable machine-readable JSON")
	cmd.AddCommand(newIdentityAuthoritySetCmd(), newIdentityBindingMutationCmd("bind"), newIdentityBindingMutationCmd("unbind"), newIdentityBindingMutationCmd("rotate"), newIdentityAuthorityShowCmd(), newIdentityListCmd(), newIdentityDeriveCmd(), newIdentityDaemonCmd(), newIdentityRequestBindCmd(), newIdentitySAMLVerifyCmd(), newIdentitySAMLIssuerCmd())
	return cmd
}
func decodeIdentityDocument(cmd *cobra.Command, path string, out any) error {
	raw, err := readCommandDocument(cmd, path)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err = d.Decode(out); err != nil {
		return exitError(exitUsage, err)
	}
	var extra any
	if err = d.Decode(&extra); err != io.EOF {
		return exitError(exitUsage, fmt.Errorf("identity document must contain one JSON value"))
	}
	return nil
}
func newIdentityAuthoritySetCmd() *cobra.Command {
	m := defaultMutationOptions()
	var expected string
	cmd := &cobra.Command{Use: "authority-set <file|->", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		var p protocol.IdentityAuthorityV1
		if err := decodeIdentityDocument(cmd, args[0], &p); err != nil {
			return err
		}
		p, err := protocol.CanonicalIdentityAuthorityV1(p)
		if err != nil {
			return exitError(exitUsage, err)
		}
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		ev, err := nip34.BuildIdentityAuthorityEntityEvent(p, time.Now().UTC())
		if err != nil {
			return err
		}
		if err = signTeamPolicyEvent(cmd.Context(), signer, ev); err != nil {
			return err
		}
		params := map[string]any{"repo_addr": p.Repository, "identity_authority_event": ev}
		if strings.TrimSpace(expected) != "" {
			params["expected_event_id"] = strings.TrimSpace(expected)
		}
		command, err := buildAgentCommand("identity-authority-set", m, params)
		if err != nil {
			return err
		}
		return runTeamPolicyCommand(cmd, teamPolicySubmission{schema: identityResultSchema, operation: "identity-authority-set", command: command, public: []*gonostr.Event{ev}, textRow: fmt.Sprintf("identity-authority\t%s\t%s", p.Repository, ev.ID.Hex()), evidenceIDs: signedEventIDs(ev)}, m, signer, map[string]any{"repository": p.Repository, "identity_authority_event_id": ev.ID.Hex()})
	}}
	cmd.Flags().StringVar(&expected, "expected-event-id", "", "Current authority event ID")
	addMutationFlags(cmd, &m)
	return cmd
}
func newIdentityBindingMutationCmd(action string) *cobra.Command {
	m := defaultMutationOptions()
	var expected string
	cmd := &cobra.Command{Use: action + " <file|->", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		var p protocol.IdentityBindingV1
		if err := decodeIdentityDocument(cmd, args[0], &p); err != nil {
			return err
		}
		if string(p.Action) != action {
			return exitError(exitUsage, fmt.Errorf("identity action must be %s", action))
		}
		p, err := protocol.CanonicalIdentityBindingV1(p)
		if err != nil {
			return exitError(exitUsage, err)
		}
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		ev, err := nip34.BuildIdentityBindingEntityEvent(p, time.Now().UTC())
		if err != nil {
			return err
		}
		if err = signTeamPolicyEvent(cmd.Context(), signer, ev); err != nil {
			return err
		}
		params := map[string]any{"repo_addr": p.Repository, "identity_binding_event": ev}
		if strings.TrimSpace(expected) != "" {
			params["expected_event_id"] = strings.TrimSpace(expected)
		}
		command, err := buildAgentCommand("identity-"+action, m, params)
		if err != nil {
			return err
		}
		return runTeamPolicyCommand(cmd, teamPolicySubmission{schema: identityResultSchema, operation: "identity-" + action, command: command, public: []*gonostr.Event{ev}, textRow: fmt.Sprintf("identity-%s\t%s\t%s\t%s", action, p.SubjectHash, p.PubKey, ev.ID.Hex()), evidenceIDs: signedEventIDs(ev)}, m, signer, map[string]any{"repository": p.Repository, "subject_hash": p.SubjectHash, "pubkey": p.PubKey, "identity_binding_event_id": ev.ID.Hex()})
	}}
	cmd.Flags().StringVar(&expected, "expected-event-id", "", "Current binding event ID")
	if action != "bind" {
		_ = cmd.MarkFlagRequired("expected-event-id")
	}
	addMutationFlags(cmd, &m)
	return cmd
}
func newIdentityAuthorityShowCmd() *cobra.Command {
	o := defaultTeamPolicyIndexOptions()
	cmd := &cobra.Command{Use: "authority-show", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		s, repo, g, err := openCustomerIndex(cmd, &o)
		if err != nil {
			return err
		}
		defer s.Close()
		var r indexstore.IdentityAuthorityRecord
		var found bool
		err = s.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			r, found, e = tx.IdentityAuthority(cmd.Context(), repo, g)
			return e
		})
		if err != nil {
			return err
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"schema": "manifest.identity-authority-show.v1", "repository": repo, "found": found, "record": r})
		}
		if found {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", r.Authority.AuthorityPubKey, r.EventID, r.Completeness)
		}
		return err
	}}
	addTeamPolicyIndexFlags(cmd, &o)
	return cmd
}
func newIdentityListCmd() *cobra.Command {
	o := defaultTeamPolicyIndexOptions()
	var pubkey, issuer string
	var limit int
	cmd := &cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		s, repo, g, err := openCustomerIndex(cmd, &o)
		if err != nil {
			return err
		}
		defer s.Close()
		var rows []indexstore.IdentityBindingRecord
		err = s.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			rows, e = tx.ListIdentityBindings(cmd.Context(), g, indexstore.IdentityBindingQuery{Repository: repo, PubKey: strings.ToLower(strings.TrimSpace(pubkey)), Issuer: strings.TrimSpace(issuer), Limit: limit})
			return e
		})
		if err != nil {
			return err
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"schema": "manifest.identity-binding-list.v1", "repository": repo, "bindings": rows})
		}
		for _, r := range rows {
			if _, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\t%s\n", r.SubjectHash, r.Binding.Issuer, r.Binding.PubKey, r.Binding.Action, r.EventID); err != nil {
				return err
			}
		}
		return nil
	}}
	cmd.Flags().StringVar(&pubkey, "pubkey", "", "Filter by bound pubkey")
	cmd.Flags().StringVar(&issuer, "issuer", "", "Filter by issuer")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum results")
	addTeamPolicyIndexFlags(cmd, &o)
	return cmd
}
func newIdentityDeriveCmd() *cobra.Command {
	o := defaultTeamPolicyIndexOptions()
	var issuer, subject string
	cmd := &cobra.Command{Use: "derive", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		s, repo, g, err := openCustomerIndex(cmd, &o)
		if err != nil {
			return err
		}
		defer s.Close()
		var r indexstore.IdentityAuthorityRecord
		var found bool
		err = s.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			r, found, e = tx.IdentityAuthority(cmd.Context(), repo, g)
			return e
		})
		if err != nil {
			return err
		}
		if !found || r.Completeness != indexstore.CompletenessComplete {
			return exitError(exitIncomplete, fmt.Errorf("identity authority projection is unavailable"))
		}
		hash, err := protocol.IdentitySubjectHash(r.Authority.Salt, issuer, subject)
		if err != nil {
			return exitError(exitUsage, err)
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"schema": "manifest.identity-derive.v1", "repository": repo, "issuer": issuer, "subject_hash": hash})
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), hash)
		return err
	}}
	cmd.Flags().StringVar(&issuer, "issuer", "", "OIDC issuer URL")
	cmd.Flags().StringVar(&subject, "subject", "", "Raw subject (used locally and never published)")
	_ = cmd.MarkFlagRequired("issuer")
	_ = cmd.MarkFlagRequired("subject")
	addTeamPolicyIndexFlags(cmd, &o)
	return cmd
}
