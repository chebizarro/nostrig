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
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/identitydaemon"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/spf13/cobra"
)

// Seams for the identity daemon, in the style daemon_cli.go already uses for
// the local daemon supervisor.
//
// The RunE closure below is the only place that connects resolved SAML
// configuration to a served handler, and connecting them is the entire
// subject of nostrig-upnu -- ResolveSAMLService and AttachSAML were correct,
// tested, and simply never called. Without a seam that segment is
// untestable, because it sits behind a live NIP-46 bunker connection and a
// blocking ListenAndServe, and "untestable" is how the call went missing in
// the first place.
var (
	identityDaemonSigner = func(ctx context.Context, bunkerURL, clientSecretKey string) (nip34.Signer, error) {
		if strings.TrimSpace(bunkerURL) == "" {
			bunkerURL = strings.TrimSpace(os.Getenv("MANIFEST_SIGNER_BUNKER_URL"))
		}
		if bunkerURL == "" {
			return nil, errors.New("identity daemon requires an identity-authority NIP-46 signer")
		}
		signer, _, err := cliapp.ResolveSigner(ctx, cliapp.SignerOptions{BunkerURL: bunkerURL, ClientSecretKey: clientSecretKey}, true)
		return signer, err
	}
	serveIdentityDaemon = func(server *http.Server) error { return server.ListenAndServe() }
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

// identityDaemonSAMLOptions is the local, non-authoritative half of SAML
// daemon configuration.
//
// Note what is NOT here: trust anchors. A SAML deployment's whole security
// rests on which certificates may sign an assertion, and those live only in
// the owner-signed manifest.identity-authority.v1 document, reachable through
// `manifest identity saml-issuer add`. There is deliberately no
// --saml-trust-anchor flag, because a flag that names a file is a flag that
// can name a file that is not there, and the tempting reading of that -- "no
// anchors configured" -- is indistinguishable in code from "accept anything".
// Local configuration here can only narrow the signed allowlist; it can never
// add an issuer and never supplies an anchor.
type identityDaemonSAMLOptions struct {
	enabled              bool
	entityID             string
	acsURL               string
	issuers              []string
	maxAssertionLifetime time.Duration
}

func addIdentityDaemonSAMLFlags(cmd *cobra.Command, o *identityDaemonSAMLOptions) {
	cmd.Flags().BoolVar(&o.enabled, "saml-enabled", false, "Enable the SAML 2.0 assertion bridge (MANIFEST_SAML_ENABLED)")
	cmd.Flags().StringVar(&o.entityID, "saml-entity-id", "", "Service provider entity ID assertions must name as audience (MANIFEST_SAML_ENTITY_ID)")
	cmd.Flags().StringVar(&o.acsURL, "saml-acs-url", "", "Assertion consumer service URL; defaults to <public-base-url>"+identitydaemon.SAMLACSPath+" (MANIFEST_SAML_ACS_URL)")
	// StringArray for the same reason --oidc-client is: an entity ID is a URL,
	// a URL path may legally contain a comma, and a flag that silently split
	// one issuer into two would refuse both as unallowlisted.
	cmd.Flags().StringArrayVar(&o.issuers, "saml-issuer", nil, "Signed-allowlisted SAML issuer entity ID to serve; repeatable, default all (MANIFEST_SAML_ISSUERS, comma-separated)")
	cmd.Flags().DurationVar(&o.maxAssertionLifetime, "saml-max-assertion-lifetime", 0, "Widest accepted assertion condition window; 0 uses the 1h default (MANIFEST_SAML_MAX_ASSERTION_LIFETIME)")
}

// identityDaemonSAMLEnv folds environment configuration into the flag values.
//
// Environment is a fallback, never an override: a flag the operator actually
// typed wins. An environment value that cannot be parsed is refused rather
// than ignored, because ignoring it silently would mean an operator who set
// MANIFEST_SAML_MAX_ASSERTION_LIFETIME="1 hour" gets the default window and no
// indication that their narrowing did not take effect.
func identityDaemonSAMLEnv(cmd *cobra.Command, o identityDaemonSAMLOptions) (identityDaemonSAMLOptions, error) {
	changed := func(name string) bool { return cmd != nil && cmd.Flags().Changed(name) }
	if !changed("saml-enabled") {
		if raw, ok := envutil.Lookup("MANIFEST_SAML_ENABLED"); ok && strings.TrimSpace(raw) != "" {
			value, err := strconv.ParseBool(strings.TrimSpace(raw))
			if err != nil {
				return o, errors.New("MANIFEST_SAML_ENABLED must be a boolean")
			}
			o.enabled = value
		}
	}
	if !changed("saml-entity-id") && strings.TrimSpace(o.entityID) == "" {
		o.entityID = envutil.Get("MANIFEST_SAML_ENTITY_ID")
	}
	if !changed("saml-acs-url") && strings.TrimSpace(o.acsURL) == "" {
		o.acsURL = envutil.Get("MANIFEST_SAML_ACS_URL")
	}
	if !changed("saml-issuer") && len(o.issuers) == 0 {
		if raw := strings.TrimSpace(envutil.Get("MANIFEST_SAML_ISSUERS")); raw != "" {
			o.issuers = strings.Split(raw, ",")
		}
	}
	if !changed("saml-max-assertion-lifetime") && o.maxAssertionLifetime == 0 {
		if raw := strings.TrimSpace(envutil.Get("MANIFEST_SAML_MAX_ASSERTION_LIFETIME")); raw != "" {
			value, err := time.ParseDuration(raw)
			if err != nil {
				return o, errors.New("MANIFEST_SAML_MAX_ASSERTION_LIFETIME must be a Go duration")
			}
			o.maxAssertionLifetime = value
		}
	}
	return o, nil
}

// resolveIdentityDaemonSAML turns daemon configuration into the service the
// runtime will serve, or (nil, nil) when SAML is not enabled.
//
// Every refusal here is a refusal to start. That is the point: the alternative
// to a daemon that will not start is a daemon serving an assertion consumer
// service whose audience, recipient, or issuer set is not the one the operator
// believes they configured.
func resolveIdentityDaemonSAML(o identityDaemonSAMLOptions, publicBaseURL string, authority protocol.IdentityAuthorityV1) (*identitydaemon.SAMLService, error) {
	entityID := strings.TrimSpace(o.entityID)
	acsURL := strings.TrimSpace(o.acsURL)
	issuers := make([]string, 0, len(o.issuers))
	for _, raw := range o.issuers {
		value := strings.TrimSpace(raw)
		if value == "" {
			return nil, errors.New("--saml-issuer must not be empty")
		}
		issuers = append(issuers, value)
	}

	if !o.enabled {
		// Configuration without the switch is refused rather than ignored. A
		// daemon that quietly served no SAML while the operator had supplied an
		// entity ID and issuer list would look configured, answer 404 at the
		// ACS, and be diagnosed as an IdP problem.
		if entityID != "" || acsURL != "" || len(issuers) != 0 || o.maxAssertionLifetime != 0 {
			return nil, errors.New("SAML configuration was supplied without --saml-enabled")
		}
		return nil, nil
	}
	if entityID == "" {
		return nil, errors.New("--saml-enabled requires --saml-entity-id")
	}
	// The ACS URL is not free-form. This daemon serves exactly one assertion
	// consumer service, at a fixed path below its public base, and that URL is
	// also the only Recipient an assertion may name. Letting configuration set
	// a third value would mean assertions are checked against a URL that
	// nothing listens on, which every assertion would fail -- or, worse, that
	// an operator points at a proxy alias and the Recipient binding silently
	// stops describing where the assertion was actually delivered.
	expectedACS := publicBaseURL + identitydaemon.SAMLACSPath
	if acsURL == "" {
		acsURL = expectedACS
	}
	if acsURL != expectedACS {
		return nil, fmt.Errorf("--saml-acs-url must be the assertion consumer service this daemon serves (%s)", expectedACS)
	}
	// ResolveSAMLService performs the rest: canonical-HTTPS shape for both
	// URLs, refusal when signed state allowlists no SAML issuer at all, and
	// refusal of any named issuer the signed allowlist does not carry.
	return identitydaemon.ResolveSAMLService(identitydaemon.SAMLServiceConfig{
		EntityID: entityID, ACSURL: acsURL, Issuers: issuers,
		MaxAssertionLifetime: o.maxAssertionLifetime,
	}, authority)
}

func newIdentityDaemonCmd() *cobra.Command {
	idx := defaultTeamPolicyIndexOptions()
	var listen, publicBase, journal, bunker, signerSecret, scimBearerFile string
	var clients []string
	var scimEnabled, allowExternalListen bool
	var samlOptions identityDaemonSAMLOptions
	m := defaultMutationOptions()
	cmd := &cobra.Command{Use: "daemon", Short: "Run the OIDC and SAML identification bridge", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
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
		// SAML is resolved here -- against signed state, before any signer is
		// connected or any journal is opened -- and attached below once the
		// runtime exists. Configuration that would produce a wrong assertion
		// consumer service is a refusal to start, and refusing it before the
		// side effects begin keeps that refusal cheap and unambiguous.
		samlSettings, err := identityDaemonSAMLEnv(cmd, samlOptions)
		if err != nil {
			store.Close()
			return err
		}
		samlService, err := resolveIdentityDaemonSAML(samlSettings, publicBase, authority.Authority)
		if err != nil {
			store.Close()
			return err
		}
		signer, err := identityDaemonSigner(cmd.Context(), bunker, signerSecret)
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
		if samlService != nil {
			if err = runtime.AttachSAML(samlService); err != nil {
				journalStore.Close()
				store.Close()
				return err
			}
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
		if runtime.SAML() != nil {
			cmd.PrintErrln("identity daemon: SAML assertion consumer service at " + publicBase + identitydaemon.SAMLACSPath + "; assertions identify subjects only")
		}
		err = serveIdentityDaemon(server)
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
	// StringArray, not StringSlice. A StringSlice splits its value on commas,
	// so `--oidc-client issuer,client-id,secret-file` arrived here as THREE
	// separate entries, each of which then failed the three-part parse below
	// with "must be issuer,client-id,owner-only-secret-file" -- the exact
	// syntax the operator had just used. Because the flag is also required,
	// that made `manifest identity daemon` impossible to start at all.
	cmd.Flags().StringArrayVar(&clients, "oidc-client", nil, "issuer,client-id,owner-only-secret-file (repeatable)")
	cmd.Flags().StringVar(&bunker, "signer-bunker-url", "", "Identity-authority NIP-46 bunker URL")
	cmd.Flags().StringVar(&signerSecret, "signer-client-secret-key", "", "NIP-46 client secret key")
	cmd.Flags().BoolVar(&scimEnabled, "scim-enabled", false, "Enable the signed-grant SCIM subset")
	cmd.Flags().StringVar(&scimBearerFile, "scim-bearer-secret-file", "", "Owner-only file containing the SCIM bearer token")
	cmd.Flags().BoolVar(&allowExternalListen, "allow-external-listen", false, "Allow non-loopback listen behind a TLS reverse proxy")
	addIdentityDaemonSAMLFlags(cmd, &samlOptions)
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
