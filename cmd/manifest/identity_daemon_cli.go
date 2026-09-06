package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/identitydaemon"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/spf13/cobra"
)

type identityDaemonPublisher struct {
	signer     nip34.Signer
	runtime    *cliapp.Runtime
	recipient  string
	relays     []string
	timeout    time.Duration
	index      indexstore.Store
	generation string
}

func (p *identityDaemonPublisher) Prepare(ctx context.Context, b protocol.IdentityBindingV1) (identitydaemon.Artifact, error) {
	event, err := nip34.BuildIdentityBindingEntityEvent(b, time.Now().UTC())
	if err != nil {
		return identitydaemon.Artifact{}, err
	}
	if err = signTeamPolicyEvent(ctx, p.signer, event); err != nil {
		return identitydaemon.Artifact{}, err
	}
	command, err := cliapp.BuildMutationCommand("identity-bind", p.recipient, map[string]any{"repo_addr": b.Repository, "identity_binding_event": event}, time.Now().UTC())
	if err != nil {
		return identitydaemon.Artifact{}, err
	}
	prepared, err := p.runtime.PrepareSignedMutationTransport(ctx, cliapp.MutationRequest{CLIOperation: "identity-bind", Recipient: p.recipient}, command, p.signer)
	if err != nil {
		return identitydaemon.Artifact{}, err
	}
	return identitydaemon.Artifact{Operation: "identity-bind", InnerEventJSON: prepared.InnerEventJSON(), GiftWrapEventJSON: prepared.GiftWrapEventJSON(), RequestEventID: prepared.RequestEventID(), PublishedEventID: prepared.PublishedEventID(), Recipient: prepared.Recipient(), CorrelationID: prepared.CorrelationID()}, nil
}
func (p *identityDaemonPublisher) Publish(ctx context.Context, a identitydaemon.Artifact) (identitydaemon.PublishResult, error) {
	prepared, err := cliapp.RestorePreparedMutation(a.InnerEventJSON, a.GiftWrapEventJSON, a.RequestEventID, a.PublishedEventID, a.Recipient, a.CorrelationID)
	if err != nil {
		return identitydaemon.PublishResult{}, err
	}
	result, err := p.runtime.ExecutePreparedMutation(ctx, cliapp.MutationRequest{CLIOperation: "identity-bind", Recipient: p.recipient, Relays: p.relays, Timeout: p.timeout}, prepared, p.signer)
	var payload struct {
		OperationID string `json:"operation_id"`
	}
	_ = json.Unmarshal(result.Result, &payload)
	return identitydaemon.PublishResult{Acknowledged: result.Acknowledged, AckEventID: result.ResponseEventID, OperationID: payload.OperationID}, err
}
func (p *identityDaemonPublisher) Materialized(ctx context.Context, b protocol.IdentityBindingV1, _ string) (bool, error) {
	var record indexstore.IdentityBindingRecord
	var found bool
	err := p.index.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		record, found, e = tx.IdentityBinding(ctx, indexstore.IdentityBindingKey{Repository: b.Repository, SubjectHash: b.SubjectHash}, p.generation)
		return e
	})
	return found && record.Binding.PubKey == b.PubKey && record.Binding.Action == protocol.IdentityBindingBind, err
}

func newIdentityDaemonCmd() *cobra.Command {
	idx := defaultTeamPolicyIndexOptions()
	var listen, publicBase, journal, bunker, signerSecret, scimBearerFile string
	var clients []string
	var scimEnabled, allowExternalListen bool
	m := defaultMutationOptions()
	cmd := &cobra.Command{Use: "daemon", Short: "Run the OIDC identification bridge", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		store, repo, generation, err := openCustomerIndex(cmd, &idx)
		if err != nil {
			return err
		}
		var authority indexstore.IdentityAuthorityRecord
		var found bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			authority, found, e = tx.IdentityAuthority(cmd.Context(), repo, generation)
			return e
		})
		if err != nil || !found || authority.Completeness != indexstore.CompletenessComplete {
			store.Close()
			return errors.New("complete signed identity-authority projection is required")
		}
		configured := make([]identitydaemon.ClientConfig, 0, len(clients))
		for _, raw := range clients {
			parts := strings.SplitN(raw, ",", 3)
			if len(parts) != 3 {
				store.Close()
				return errors.New("--oidc-client must be issuer,client-id,owner-only-secret-file")
			}
			configured = append(configured, identitydaemon.ClientConfig{Issuer: parts[0], ClientID: parts[1], ClientSecretFile: parts[2]})
		}
		resolved, err := identitydaemon.ResolveClients(identitydaemon.Config{Clients: configured}, authority.Authority)
		if err != nil {
			store.Close()
			return err
		}
		if strings.TrimSpace(bunker) == "" {
			bunker = strings.TrimSpace(os.Getenv("MANIFEST_SIGNER_BUNKER_URL"))
		}
		if bunker == "" {
			store.Close()
			return errors.New("identity daemon requires an identity-authority NIP-46 signer")
		}
		signer, _, err := cliapp.ResolveSigner(cmd.Context(), cliapp.SignerOptions{BunkerURL: bunker, ClientSecretKey: signerSecret}, true)
		if err != nil {
			store.Close()
			return err
		}
		pubkey, err := cliapp.PublicKeyFromSigner(cmd.Context(), signer)
		if err != nil || pubkey != authority.Authority.AuthorityPubKey {
			store.Close()
			return errors.New("NIP-46 signer is not the signed identity authority")
		}
		journalStore, err := identitydaemon.OpenStore(journal)
		if err != nil {
			store.Close()
			return err
		}
		publisher := &identityDaemonPublisher{signer: signer, runtime: cliapp.NewRuntime(cliapp.Dependencies{}), recipient: m.recipient, relays: m.relays, timeout: m.timeout, index: store, generation: generation}
		runtime, err := identitydaemon.NewRuntime(journalStore, identitydaemon.AuthoritySnapshot{Authority: authority.Authority, EventID: authority.EventID}, resolved, publicBase, identitydaemon.PinnedClientFactory{}.Client, publisher)
		if err != nil {
			journalStore.Close()
			store.Close()
			return err
		}
		if scimEnabled {
			if authority.Authority.SCIM != nil {
				for _, mapping := range authority.Authority.SCIM.Groups {
					if err = taskfabric.ValidateGrantMethodScopes(mapping.MethodScopes); err != nil {
						journalStore.Close()
						store.Close()
						return fmt.Errorf("signed SCIM mapping: %w", err)
					}
				}
			}
			if err = identitydaemon.ValidateSCIMListener(listen, allowExternalListen); err != nil {
				journalStore.Close()
				store.Close()
				return err
			}
			auth, loadErr := identitydaemon.LoadSCIMAuth(scimBearerFile)
			if loadErr != nil {
				journalStore.Close()
				store.Close()
				return loadErr
			}
			provisioner := &manifestSCIMProvisioner{signer: signer, runtime: cliapp.NewRuntime(cliapp.Dependencies{}), recipient: m.recipient, relays: m.relays, timeout: m.timeout, store: store, repository: repo, policy: authority.Authority.Policy, policyEventID: authority.Authority.PolicyEventID}
			bindings := manifestSCIMBindingResolver{store: store, repository: repo}
			service, serviceErr := identitydaemon.NewSCIMService(journalStore, authority.Authority, auth, bindings, provisioner)
			if serviceErr != nil {
				journalStore.Close()
				store.Close()
				return serviceErr
			}
			runtime.AttachSCIM(service)
		}
		if err = runtime.Resume(cmd.Context()); err != nil {
			journalStore.Close()
			store.Close()
			return err
		}
		if runtime.SCIM() != nil {
			if err = runtime.SCIM().Reconcile(cmd.Context()); err != nil {
				journalStore.Close()
				store.Close()
				return err
			}
		}
		go func() {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-cmd.Context().Done():
					return
				case <-ticker.C:
					if runtime.Resume(cmd.Context()) != nil {
						cmd.PrintErrln("identity daemon: signed binding retry remains pending")
					}
					if runtime.SCIM() != nil && runtime.SCIM().Reconcile(cmd.Context()) != nil {
						cmd.PrintErrln("identity daemon: SCIM signed operation remains pending")
					}
				}
			}
		}()
		server := &http.Server{Addr: listen, Handler: runtime.Handler(), ReadHeaderTimeout: 5 * time.Second}
		cmd.PrintErrln("identity daemon: OIDC identifies subjects only; Manifest authentication remains NIP-07/NIP-46")
		err = server.ListenAndServe()
		journalStore.Close()
		store.Close()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}}
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1:8091", "HTTP listen address")
	cmd.Flags().StringVar(&publicBase, "public-base-url", "", "Public HTTPS base URL for the OIDC callback")
	cmd.Flags().StringVar(&journal, "journal", ".manifest/identity-daemon.sqlite", "Owner-local operational journal")
	cmd.Flags().StringSliceVar(&clients, "oidc-client", nil, "issuer,client-id,owner-only-secret-file (repeatable)")
	cmd.Flags().StringVar(&bunker, "signer-bunker-url", "", "Identity-authority NIP-46 bunker URL")
	cmd.Flags().StringVar(&signerSecret, "signer-client-secret-key", "", "NIP-46 client secret key")
	cmd.Flags().BoolVar(&scimEnabled, "scim-enabled", false, "Enable the signed-grant SCIM subset")
	cmd.Flags().StringVar(&scimBearerFile, "scim-bearer-secret-file", "", "Owner-only file containing the SCIM bearer token")
	cmd.Flags().BoolVar(&allowExternalListen, "allow-external-listen", false, "Allow non-loopback listen behind a TLS reverse proxy")
	cmd.Flags().StringVar(&m.recipient, "recipient", strings.TrimSpace(os.Getenv("MANIFEST_RECIPIENT")), "ContextVM coordinator pubkey")
	cmd.Flags().StringSliceVar(&m.relays, "relay", nil, "Relay WebSocket URL (repeatable)")
	cmd.Flags().DurationVar(&m.timeout, "response-timeout", 30*time.Second, "Bound for publication and response")
	_ = cmd.MarkFlagRequired("public-base-url")
	_ = cmd.MarkFlagRequired("oidc-client")
	addTeamPolicyIndexFlags(cmd, &idx)
	return cmd
}

func newIdentityRequestBindCmd() *cobra.Command {
	idx := defaultTeamPolicyIndexOptions()
	var issuer, subject, nonce, requestID string
	var signing signingOptions
	cmd := &cobra.Command{Use: "request-bind", Short: "Sign a pubkey-side OIDC binding challenge", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		store, repo, generation, err := openCustomerIndex(cmd, &idx)
		if err != nil {
			return err
		}
		defer store.Close()
		var authority indexstore.IdentityAuthorityRecord
		var found bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			authority, found, e = tx.IdentityAuthority(cmd.Context(), repo, generation)
			return e
		})
		if err != nil || !found {
			return errors.New("signed identity-authority projection is required")
		}
		allowed := false
		for _, v := range authority.Authority.OIDCIssuers {
			if v == issuer {
				allowed = true
			}
		}
		if !allowed {
			return errors.New("issuer is not allowed by signed identity-authority state")
		}
		hash, err := protocol.IdentitySubjectHash(authority.Authority.Salt, issuer, subject)
		if err != nil {
			return err
		}
		signer, _, err := signerFromOptions(cmd.Context(), signing, true)
		if err != nil {
			return err
		}
		pubkey, err := publicKeyFromSigner(cmd.Context(), signer)
		if err != nil {
			return err
		}
		if nonce == "" {
			nonce = identityRandom()
		}
		if requestID == "" {
			requestID = identityRandom()
		}
		event, err := identitydaemon.SignChallenge(cmd.Context(), signer, identitydaemon.BindingChallenge{RequestID: requestID, Repository: repo, Issuer: issuer, SubjectHash: hash, PubKey: pubkey, Nonce: nonce}, time.Now().UTC())
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(event)
	}}
	cmd.Flags().StringVar(&issuer, "issuer", "", "Signed-allowlisted OIDC issuer")
	cmd.Flags().StringVar(&subject, "subject", "", "Raw subject used locally and never published")
	cmd.Flags().StringVar(&nonce, "nonce", "", "One-use binding nonce (generated if omitted)")
	cmd.Flags().StringVar(&requestID, "request-id", "", "One-use request ID (generated if omitted)")
	_ = cmd.MarkFlagRequired("issuer")
	_ = cmd.MarkFlagRequired("subject")
	addSigningFlags(cmd, &signing)
	addTeamPolicyIndexFlags(cmd, &idx)
	return cmd
}
func identityRandom() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("secure random source failed: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
