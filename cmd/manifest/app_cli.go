package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const appResultSchema = "manifest.app-command-result.v1"

type appSourceOptions struct{ repository, policy, policyEventID, originsEventID, previousEventID string }

func defaultAppSourceOptions() appSourceOptions {
	return appSourceOptions{repository: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))}
}

func addAppSourceFlags(cmd *cobra.Command, o *appSourceOptions) {
	cmd.Flags().StringVar(&o.repository, "repo-addr", o.repository, "Anchor repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&o.policy, "policy", "", "Repository policy coordinate")
	cmd.Flags().StringVar(&o.policyEventID, "policy-event-id", "", "Exact repository policy revision")
	cmd.Flags().StringVar(&o.originsEventID, "origins-event-id", "", "Exact signed origin allowlist revision the URLs were checked against; defaults to the current projected revision")
	cmd.Flags().StringVar(&o.previousEventID, "previous-event-id", "", "App revision this one replaces")
}

func newAppCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "app", Short: "Register, revise, read, and revoke signed third-party app registrations"}
	cmd.PersistentFlags().Bool("json", false, "Emit stable machine-readable JSON")
	cmd.AddCommand(
		newAppPublishCmd("register", protocol.AppRegistrationRegister, false),
		newAppPublishCmd("update", protocol.AppRegistrationUpdate, true),
		newAppRevokeCmd(), newAppInstallCmd(), newAppListCmd(), newAppShowCmd(),
		newAppRedirectValidateCmd(),
	)
	return cmd
}

// newAppRedirectValidateCmd answers one question a browser install flow must
// answer before it does anything else: is this return URL one this app
// declared?
//
// It is READ-ONLY and signs nothing. That is the whole point -- it is the
// refuse-before-mint check made scriptable, so an operator or an integration
// can verify a callback URL against signed state without first building a
// consent challenge, and certainly without publishing one. It resolves the
// registration from the index and validates through the same
// protocol.ValidateAppInstallRedirectURI the derivation path uses, so a URL
// this command admits is exactly a URL a state token may be bound to.
//
// EXIT-CODE CONTRACT. `--json` changes the SHAPE of the output, never the exit
// status; both modes exit identically for identical state:
//
//	0             the return URL is admitted ("admitted":true)
//	exitUsage     the invocation, or the URL, is refused ("admitted":false)
//	exitNotFound  no registration resolves under this coordinate ("found":false)
//
// A refusal ALWAYS writes the envelope BEFORE it exits non-zero, so the two
// signals agree and an integration may gate on either one: it can read WHY
// from stdout, or it can branch on $? alone and never parse the body. The
// failure this shape exists to prevent is `return writeJSON(...)` on a refusal
// -- that states "admitted":false in the body while telling the shell the
// operation succeeded, and any caller gating on exit status then treats a
// revoked app's callback as admitted.
func newAppRedirectValidateCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var redirectURI, eventID string
	cmd := &cobra.Command{
		Use: "redirect-validate <app-coordinate>", Args: cobra.ExactArgs(1),
		Short: "Check a concrete redirect URI against an app registration's declared patterns",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(redirectURI) == "" {
				return exitError(exitUsage, fmt.Errorf("--redirect-uri is required"))
			}
			store, repo, generation, err := openAppIndex(cmd, &opts)
			if err != nil {
				return err
			}
			defer store.Close()
			var record indexstore.AppRegistrationRecord
			var found bool
			err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
				var e error
				if eventID != "" {
					record, found, e = tx.AppRegistrationRevision(cmd.Context(), repo, generation, eventID)
					if e == nil && found && record.Coordinate != args[0] {
						return fmt.Errorf("revision %s does not belong to app %s", eventID, args[0])
					}
					return e
				}
				key, keyErr := indexstore.AppRegistrationKeyForCoordinate(args[0])
				if keyErr != nil {
					return keyErr
				}
				record, found, e = tx.AppRegistration(cmd.Context(), key, generation)
				return e
			})
			if err != nil {
				return exitError(exitUsage, err)
			}
			// refuse is the ONE place a not-admitted answer leaves this command.
			// Routing every refusal through it is what keeps the body and the exit
			// status from disagreeing: the envelope is written first so the reason
			// survives, and the coded error is returned unconditionally so the
			// refusal is still a refusal to a caller that only reads $?.
			refuse := func(code int, reason error, envelope map[string]any) error {
				if agentJSON(cmd) {
					if writeErr := writeJSON(cmd.OutOrStdout(), envelope); writeErr != nil {
						return writeErr
					}
				}
				return exitError(code, reason)
			}
			if !found {
				return refuse(exitNotFound, fmt.Errorf("app registration not found"), map[string]any{
					"schema": "manifest.app-redirect-validate.v1", "repository": repo,
					"coordinate": args[0], "found": false, "admitted": false,
					"reason": "app registration not found",
				})
			}
			// A revoked app admits nothing: its installations are inert, so a
			// callback URL against it is a callback to an app that is spent.
			if record.App.Revoked() {
				return refuse(exitUsage, fmt.Errorf("app registration is revoked"), map[string]any{
					"schema": "manifest.app-redirect-validate.v1", "repository": repo,
					"coordinate": args[0], "found": true, "admitted": false,
					"event_id": record.EventID, "reason": "app registration is revoked",
				})
			}
			canonical, admitErr := protocol.ValidateAppInstallRedirectURI(record.App.RedirectURIPatterns, strings.TrimSpace(redirectURI))
			result := map[string]any{
				"schema": "manifest.app-redirect-validate.v1", "repository": repo,
				"coordinate": args[0], "found": true, "event_id": record.EventID,
				"admitted": admitErr == nil,
				// The narrowed lifetime is reported because it is the other
				// thing a redirect flow must respect and cannot discover from
				// the registration.
				"max_consent_ttl_seconds": protocol.MaxAppInstallRedirectTTLSeconds,
			}
			if admitErr != nil {
				result["reason"] = admitErr.Error()
				return refuse(exitUsage, admitErr, result)
			}
			result["redirect_uri"] = canonical
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), result)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "admitted\t%s\t%s\n", args[0], canonical)
			return err
		},
	}
	cmd.Flags().StringVar(&redirectURI, "redirect-uri", "", "Concrete HTTPS return URL to check")
	cmd.Flags().StringVar(&eventID, "event-id", "", "Validate against one exact registration revision")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newAppPublishCmd(name string, action protocol.AppRegistrationAction, expected bool) *cobra.Command {
	opts := defaultAppSourceOptions()
	var expectedID string
	mutation := defaultMutationOptions()
	index := defaultTeamPolicyIndexOptions()
	cmd := &cobra.Command{Use: name + " <file|->", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if expected && strings.TrimSpace(expectedID) == "" {
			return exitError(exitUsage, fmt.Errorf("--expected-event-id is required"))
		}
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		author, err := publicKeyFromSigner(cmd.Context(), signer)
		if err != nil {
			return err
		}
		payload, err := loadAppRegistration(cmd, args[0], &opts, &index, author, action)
		if err != nil {
			return exitError(exitUsage, err)
		}
		return submitAppRegistration(cmd, "app-"+name, payload, expectedID, mutation, signer)
	}}
	addAppSourceFlags(cmd, &opts)
	cmd.Flags().StringVar(&expectedID, "expected-event-id", "", "Current indexed app registration event ID")
	// Only the index location is offered here: the repository already comes
	// from --repo-addr above, and two flags naming one repository could
	// disagree.
	cmd.Flags().StringVar(&index.indexDB, "index-db", "", "Read-only SQLite index used to resolve the current origin allowlist revision")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// newAppRevokeCmd builds the tombstone from the projected current revision
// rather than asking the operator to restate it. A revocation may change
// nothing but revoked_at, so restating the record by hand could only introduce
// a difference the protocol would then refuse.
func newAppRevokeCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	mutation := defaultMutationOptions()
	var revokedAt int64
	cmd := &cobra.Command{Use: "revoke <app-coordinate>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		store, repo, generation, err := openAppIndex(cmd, &opts)
		if err != nil {
			return err
		}
		var record indexstore.AppRegistrationRecord
		var found bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			key, keyErr := indexstore.AppRegistrationKeyForCoordinate(args[0])
			if keyErr != nil {
				return keyErr
			}
			if key.Repository != repo {
				return fmt.Errorf("app is not anchored in repository %s", repo)
			}
			var e error
			record, found, e = tx.AppRegistration(cmd.Context(), key, generation)
			return e
		})
		store.Close()
		if err != nil {
			return exitError(exitUsage, err)
		}
		if !found {
			return exitError(exitNotFound, fmt.Errorf("app registration not found"))
		}
		if record.Completeness != indexstore.CompletenessComplete {
			return exitError(exitIncomplete, fmt.Errorf("app registration projection is incomplete"))
		}
		if record.Revoked() {
			return exitError(exitConflict, fmt.Errorf("app registration is already revoked"))
		}
		payload := record.Clone().App
		payload.PreviousEventID = record.EventID
		payload.Action = protocol.AppRegistrationRevoke
		at := revokedAt
		if at <= 0 {
			at = time.Now().UTC().Unix()
		}
		payload.RevokedAt = &at
		payload, err = protocol.CanonicalAppRegistrationV1(payload)
		if err != nil {
			return exitError(exitUsage, err)
		}
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		return submitAppRegistration(cmd, "app-revoke", payload, record.EventID, mutation, signer)
	}}
	addTeamPolicyIndexFlags(cmd, &opts)
	cmd.Flags().Int64Var(&revokedAt, "revoked-at", 0, "Revocation instant; defaults to now")
	addMutationFlags(cmd, &mutation)
	return cmd
}

func submitAppRegistration(cmd *cobra.Command, operation string, payload protocol.AppRegistrationV1, expected string, mutation mutationOptions, signer nip34.Signer) error {
	event, err := nip34.BuildAppRegistrationEntityEvent(payload, time.Now().UTC())
	if err != nil {
		return exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(cmd.Context(), signer, event); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": payload.Repository, "app_event": event}
	if strings.TrimSpace(expected) != "" {
		params["expected_event_id"] = strings.TrimSpace(expected)
	}
	command, err := buildAgentCommand(operation, mutation, params)
	if err != nil {
		return err
	}
	return runTeamPolicyCommand(cmd, teamPolicySubmission{
		schema: appResultSchema, operation: operation, command: command,
		public: []*gonostr.Event{event}, textRow: appTextRow(payload, event.ID.Hex(), ""),
		evidenceIDs: signedEventIDs(event),
	}, mutation, signer, map[string]any{
		"repository": payload.Repository, "coordinate": payload.AppCoordinate, "id": payload.ID,
		"app_event_id": event.ID.Hex(), "app_event": event,
	})
}

func loadAppRegistration(cmd *cobra.Command, path string, opts *appSourceOptions, index *teamPolicyIndexOptions, author string, action protocol.AppRegistrationAction) (protocol.AppRegistrationV1, error) {
	raw, err := readCommandDocument(cmd, path)
	if err != nil {
		return protocol.AppRegistrationV1{}, err
	}
	var payload protocol.AppRegistrationV1
	decoder := json.NewDecoder(bytes.NewReader(raw))
	// Unknown fields are refused, which is also what keeps a client secret out
	// of a registration: `client_secret` names a field this schema does not
	// have, so the document is rejected instead of published with a key the
	// protocol ignores.
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return protocol.AppRegistrationV1{}, fmt.Errorf("decode app registration: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return protocol.AppRegistrationV1{}, fmt.Errorf("app registration document must contain one JSON value")
	}
	fill := func(name string, target *string, value string) error {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil
		}
		if *target != "" && *target != value {
			return fmt.Errorf("%s disagrees with flag", name)
		}
		*target = value
		return nil
	}
	if err := fill("repository", &payload.Repository, opts.repository); err != nil {
		return protocol.AppRegistrationV1{}, err
	}
	if err := fill("policy", &payload.Policy, opts.policy); err != nil {
		return protocol.AppRegistrationV1{}, err
	}
	if err := fill("policy_event_id", &payload.PolicyEventID, opts.policyEventID); err != nil {
		return protocol.AppRegistrationV1{}, err
	}
	if err := fill("origins_event_id", &payload.OriginsEventID, opts.originsEventID); err != nil {
		return protocol.AppRegistrationV1{}, err
	}
	if err := fill("previous_event_id", &payload.PreviousEventID, opts.previousEventID); err != nil {
		return protocol.AppRegistrationV1{}, err
	}
	if payload.Schema == "" {
		payload.Schema = protocol.SchemaAppRegistrationV1
	}
	if action != "" {
		if payload.Action != "" && payload.Action != action {
			return protocol.AppRegistrationV1{}, fmt.Errorf("app registration action disagrees with command")
		}
		payload.Action = action
	}
	if payload.AppCoordinate == "" && author != "" && payload.Repository != "" && payload.ID != "" {
		payload.AppCoordinate, err = protocol.AppRegistrationCoordinate(author, payload.Repository, payload.ID)
		if err != nil {
			return protocol.AppRegistrationV1{}, err
		}
	}
	if payload.OriginsEventID == "" {
		// The pin is required, so an operator who did not state one is offered
		// the current projected allowlist rather than a refusal they would have
		// to resolve by hand.
		pinned, err := currentAppOriginsEventID(cmd, index, payload.Repository)
		if err != nil {
			return protocol.AppRegistrationV1{}, err
		}
		payload.OriginsEventID = pinned
	}
	return protocol.CanonicalAppRegistrationV1(payload)
}

func currentAppOriginsEventID(cmd *cobra.Command, opts *teamPolicyIndexOptions, repository string) (string, error) {
	if strings.TrimSpace(opts.repoAddr) == "" {
		opts.repoAddr = repository
	}
	store, repo, generation, err := openAppIndex(cmd, opts)
	if err != nil {
		return "", err
	}
	defer store.Close()
	var record indexstore.ConversationOriginsRecord
	var found bool
	err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
		var e error
		record, found, e = tx.ConversationOrigins(cmd.Context(), repo, generation)
		return e
	})
	if err != nil {
		return "", err
	}
	if !found || record.Completeness != indexstore.CompletenessComplete {
		return "", fmt.Errorf("repository has no complete signed origin allowlist; publish one with `manifest conversation origins-set` or pass --origins-event-id")
	}
	return record.EventID, nil
}

func newAppListCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var includeRevoked bool
	var limit int
	cmd := &cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if limit < 0 {
			return exitError(exitUsage, fmt.Errorf("--limit must not be negative"))
		}
		store, repo, generation, err := openAppIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		var records []indexstore.AppRegistrationRecord
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			records, e = tx.ListAppRegistrations(cmd.Context(), generation, indexstore.AppRegistrationQuery{
				Repository: repo, IncludeRevoked: includeRevoked, Limit: limit,
			})
			return e
		})
		if err != nil {
			return err
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"schema": "manifest.app-list.v1", "repository": repo, "apps": records})
		}
		for _, record := range records {
			if _, err = fmt.Fprintln(cmd.OutOrStdout(), appTextRow(record.App, record.EventID, string(record.Completeness))); err != nil {
				return err
			}
		}
		return nil
	}}
	cmd.Flags().BoolVar(&includeRevoked, "include-revoked", false, "Include revoked app registrations")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum app registrations")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func newAppShowCmd() *cobra.Command {
	opts := defaultTeamPolicyIndexOptions()
	var eventID string
	cmd := &cobra.Command{Use: "show <app-coordinate>", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		store, repo, generation, err := openAppIndex(cmd, &opts)
		if err != nil {
			return err
		}
		defer store.Close()
		var record indexstore.AppRegistrationRecord
		var found bool
		err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
			var e error
			if eventID != "" {
				record, found, e = tx.AppRegistrationRevision(cmd.Context(), repo, generation, eventID)
				if e == nil && found && record.Coordinate != args[0] {
					return fmt.Errorf("revision %s does not belong to app %s", eventID, args[0])
				}
				return e
			}
			key, keyErr := indexstore.AppRegistrationKeyForCoordinate(args[0])
			if keyErr != nil {
				return keyErr
			}
			record, found, e = tx.AppRegistration(cmd.Context(), key, generation)
			return e
		})
		if err != nil {
			return exitError(exitUsage, err)
		}
		result := map[string]any{"schema": "manifest.app-get.v1", "repository": repo, "coordinate": args[0], "found": found}
		if found {
			result["app"] = record.App
			result["event_id"] = record.EventID
			result["completeness"] = record.Completeness
			if record.Reason != "" {
				result["reason"] = record.Reason
			}
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), result)
		}
		if !found {
			return exitError(exitNotFound, fmt.Errorf("app registration not found"))
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), appTextRow(record.App, record.EventID, string(record.Completeness)))
		return err
	}}
	cmd.Flags().StringVar(&eventID, "event-id", "", "Exact retained revision")
	addTeamPolicyIndexFlags(cmd, &opts)
	return cmd
}

func openAppIndex(cmd *cobra.Command, opts *teamPolicyIndexOptions) (indexstore.Store, string, string, error) {
	resolved := indexedReadOptions{indexDB: opts.indexDB, repoAddr: opts.repoAddr, timeout: opts.timeout, allowIncomplete: opts.allowIncomplete}
	if err := resolveIndexedReadOptions(cmd, &resolved); err != nil {
		return nil, "", "", err
	}
	opts.indexDB, opts.repoAddr = resolved.indexDB, resolved.repoAddr
	store, err := indexsqlite.OpenReadOnly(cmd.Context(), opts.indexDB, indexsqlite.Options{})
	if err != nil {
		return nil, "", "", exitError(exitIncomplete, err)
	}
	var generation string
	var ok bool
	err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
		var e error
		generation, ok, e = tx.ActiveGeneration(cmd.Context(), opts.repoAddr)
		return e
	})
	if err != nil || !ok {
		store.Close()
		return nil, "", "", exitError(exitIncomplete, fmt.Errorf("repository has no active projection generation"))
	}
	return store, opts.repoAddr, generation, nil
}

func appTextRow(payload protocol.AppRegistrationV1, eventID, completeness string) string {
	profiles := make([]string, 0, len(payload.ScopeProfiles))
	for _, profile := range payload.ScopeProfiles {
		profiles = append(profiles, string(profile))
	}
	state := "active"
	if payload.Revoked() {
		state = "revoked"
	}
	return fmt.Sprintf("app\t%s\t%s\t%s\t%s\t%s\t%s\t%s", payload.AppCoordinate, eventID, state,
		payload.Name, payload.HomepageURL, strings.Join(profiles, ","), completeness)
}

// newAppInstallCmd installs one registered app onto a service public key.
//
// The flow is CLI-driven and deliberately so: everything it does is signed
// Nostr, and this command reaches no HTTP origin and holds no session.
//
// The browser redirect handshake (nostrig-qdnq) orchestrates these same two
// signatures rather than replacing them. Its state token is DERIVED from the
// consent challenge below rather than minted by a coordinator, so it adds no
// endpoint, no credential, and no kind -- see protocol.MintAppInstallState and
// docs/designs/api-ecosystem-rollout.md §2.7. Nothing here or there ever
// contacts a redirect URI; `manifest app redirect-validate` resolves the
// registered patterns to check one, and that is the whole of it.
//
// Two signatures are produced, and they say different things. The consent
// challenge says "I, this principal, approve this exact installation, now". The
// grant says "this principal is installed with this profile". The coordinator
// verifies the first before accepting the second, and the second pins the first
// so the moment of consent stays findable.
func newAppInstallCmd() *cobra.Command {
	workflow := grantWorkflow{index: defaultTeamPolicyIndexOptions(), mutation: defaultMutationOptions()}
	var appCoordinate, target, appEventID string
	var profileNames []string
	var ttlSeconds int64
	cmd := &cobra.Command{
		Use: "install", Args: cobra.NoArgs,
		Short: "Install a registered app onto a service key under one scope profile",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(appCoordinate) == "" || strings.TrimSpace(target) == "" {
				return exitError(exitUsage, fmt.Errorf("--app and --target are required"))
			}
			profiles := make([]protocol.AppScopeProfile, 0, len(profileNames))
			for _, name := range profileNames {
				profile := protocol.AppScopeProfile(strings.TrimSpace(name))
				if !profile.Valid() {
					return exitError(exitUsage, fmt.Errorf("--scope-profile %q must be one of %s", name, strings.Join(protocol.AppScopeProfileNames(), ", ")))
				}
				profiles = append(profiles, profile)
			}
			if len(profiles) == 0 {
				return exitError(exitUsage, fmt.Errorf("--scope-profile is required; choose from %s", strings.Join(protocol.AppScopeProfileNames(), ", ")))
			}
			if ttlSeconds <= 0 || ttlSeconds > protocol.MaxAppInstallChallengeTTLSeconds {
				return exitError(exitUsage, fmt.Errorf("--consent-ttl must be between 1 and %d seconds", protocol.MaxAppInstallChallengeTTLSeconds))
			}
			evidence, signer, repository, err := workflow.prepare(cmd)
			if err != nil {
				return err
			}
			installer, err := publicKeyFromSigner(cmd.Context(), signer)
			if err != nil {
				return err
			}
			pinned := strings.ToLower(strings.TrimSpace(appEventID))
			if pinned == "" {
				// Default to the app revision the installer can actually see.
				// Consent is given to what a registration declares at one
				// revision, so the pin is never left implicit on the wire.
				pinned, err = currentAppRevision(cmd, &workflow.index, repository, appCoordinate, profiles)
				if err != nil {
					return err
				}
			}
			nonce := make([]byte, protocol.AppInstallChallengeNonceBytes)
			if _, err := rand.Read(nonce); err != nil {
				return exitError(exitGeneral, err)
			}
			at := time.Now().UTC()
			challengeEvent, err := nip34.BuildAppInstallChallengeEvent(protocol.AppInstallChallengeV1{
				Schema: protocol.SchemaAppInstallChallengeV1, Repository: repository, Team: workflow.team,
				AppCoordinate: strings.TrimSpace(appCoordinate), AppEventID: pinned, ScopeProfiles: profiles,
				InstallerPubKey: installer, TargetPubKey: strings.ToLower(strings.TrimSpace(target)),
				Nonce: hex.EncodeToString(nonce), IssuedAt: at.Unix(), ExpiresAt: at.Unix() + ttlSeconds,
			}, at)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(cmd.Context(), signer, challengeEvent); err != nil {
				return err
			}
			grantEvent, err := nip34.BuildSecurityOperationEvent(workflow.request(protocol.SecurityGrantOperationV1{
				Schema: protocol.SchemaSecurityGrantV3, Team: workflow.team,
				Principal:        strings.ToLower(strings.TrimSpace(target)),
				Roles:            []protocol.GrantRole{protocol.GrantRoleIntegrationBot},
				RepositoryScopes: []string{repository},
				App: &protocol.GrantAppInstallationV1{
					AppCoordinate: strings.TrimSpace(appCoordinate), AppEventID: pinned,
					ScopeProfiles: profiles, ChallengeEventID: challengeEvent.ID.Hex(), InstallerPubKey: installer,
				},
			}, evidence.SecurityParents()...), at)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if err := signTeamPolicyEvent(cmd.Context(), signer, grantEvent); err != nil {
				return err
			}
			// The challenge travels in the command to the coordinator and is
			// never published as manifest state: it is proof of a moment, not a
			// fact about the repository.
			return workflow.submit(cmd, "app-install", signer, repository, grantEvent,
				map[string]any{"challenge_event": challengeEvent}, nil,
				fmt.Sprintf("app\tinstall\t%s\t%s\t%s\t%s", appCoordinate, protocol.AppScopeProfileList(profiles), target, grantEvent.ID.Hex()),
				map[string]any{
					"team": workflow.team, "app": appCoordinate, "app_event_id": pinned,
					"scope_profiles": protocol.AppScopeProfileList(profiles), "principal": target,
					"challenge_event_id": challengeEvent.ID.Hex(),
					"operation":          string(protocol.OpSecurityGrant), "operation_id": grantEvent.ID.Hex(),
				})
		},
	}
	cmd.Flags().StringVar(&appCoordinate, "app", "", "App registration coordinate to install")
	cmd.Flags().StringSliceVar(&profileNames, "scope-profile", nil, "Scope profile to install under; repeatable. One of "+strings.Join(protocol.AppScopeProfileNames(), ", "))
	cmd.Flags().StringVar(&target, "target", "", "Service public key the app acts as")
	cmd.Flags().StringVar(&appEventID, "app-event-id", "", "Exact app registration revision consented to; defaults to the current projected revision")
	cmd.Flags().Int64Var(&ttlSeconds, "consent-ttl", 300, "Seconds the signed consent challenge stays valid")
	addGrantWorkflowFlags(cmd, &workflow)
	return cmd
}

// currentAppRevision resolves the app revision an installer is consenting to
// and proves it declares the profile before a signature is spent.
func currentAppRevision(cmd *cobra.Command, opts *teamPolicyIndexOptions, repository, coordinate string, profiles []protocol.AppScopeProfile) (string, error) {
	if strings.TrimSpace(opts.repoAddr) == "" {
		opts.repoAddr = repository
	}
	store, repo, generation, err := openAppIndex(cmd, opts)
	if err != nil {
		return "", err
	}
	defer store.Close()
	var record indexstore.AppRegistrationRecord
	var found bool
	err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
		key, keyErr := indexstore.AppRegistrationKeyForCoordinate(coordinate)
		if keyErr != nil {
			return keyErr
		}
		if key.Repository != repo {
			return fmt.Errorf("app is not anchored in repository %s", repo)
		}
		var e error
		record, found, e = tx.AppRegistration(cmd.Context(), key, generation)
		return e
	})
	if err != nil {
		return "", exitError(exitUsage, err)
	}
	if !found {
		return "", exitError(exitNotFound, fmt.Errorf("app registration not found"))
	}
	if record.Completeness != indexstore.CompletenessComplete {
		return "", exitError(exitIncomplete, fmt.Errorf("app registration projection is incomplete"))
	}
	if record.Revoked() {
		return "", exitError(exitConflict, fmt.Errorf("app %s is revoked and cannot be installed", coordinate))
	}
	// Every profile must be one the app actually asks for at this revision, and
	// the check happens before a signature is spent rather than after.
	for _, profile := range profiles {
		declared := false
		for _, candidate := range record.App.ScopeProfiles {
			if candidate == profile {
				declared = true
				break
			}
		}
		if !declared {
			return "", exitError(exitUsage, fmt.Errorf("app %s does not request scope profile %q; it requests %s",
				coordinate, string(profile), protocol.AppScopeProfileList(record.App.ScopeProfiles)))
		}
	}
	return record.EventID, nil
}
