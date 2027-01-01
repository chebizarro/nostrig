package graphql

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// InstallTargetRefusal names a typed reason an install-target resolution was
// refused. Each value is a fixed wire token the installed app checks for.
type InstallTargetRefusal string

const (
	InstallTargetRefusalRevokedApp        InstallTargetRefusal = "revoked-app"
	InstallTargetRefusalMissingInstall    InstallTargetRefusal = "missing-installation"
	InstallTargetRefusalAppMismatch       InstallTargetRefusal = "app-mismatch"
	InstallTargetRefusalPrincipalMismatch InstallTargetRefusal = "principal-mismatch"
	InstallTargetRefusalExpiredConsent    InstallTargetRefusal = "expired-consent"
)

type InstallTargetResult struct {
	RedirectURL string
	Refusal     InstallTargetRefusal
	Message     string
}

type installTargetDeps struct {
	store         indexstore.Store
	authenticator *Authenticator
	publicBaseURL string
}

func (d installTargetDeps) resolve(ctx context.Context, request *http.Request, body []byte) (InstallTargetResult, error) {
	identity, err := d.authenticator.Authenticate(request, body)
	if err != nil {
		return InstallTargetResult{}, err
	}
	principal := strings.TrimSpace(identity.PresentedKey)
	if principal == "" || !lowercaseHex(principal, 64) {
		return InstallTargetResult{}, apiError(CodeUnauthenticated, "install-target requires a NIP-98 authenticated principal")
	}

	query := request.URL.Query()
	appCoordinate := strings.TrimSpace(query.Get("app"))
	teamCoordinate := strings.TrimSpace(query.Get("team"))

	if appCoordinate == "" || teamCoordinate == "" {
		return InstallTargetResult{}, apiError(CodeBadUserInput, "app and team query parameters are required")
	}

	repository, err := protocol.TeamAnchorRepository(teamCoordinate)
	if err != nil {
		return InstallTargetResult{}, apiError(CodeBadUserInput, fmt.Sprintf("invalid team coordinate: %v", err))
	}

	var result InstallTargetResult
	err = d.store.View(ctx, func(tx indexstore.ReadTx) error {
		generationID, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !ok {
			return apiError(CodeUnavailable, "repository index is not available")
		}

		grantKey := indexstore.RoleGrantKey{Repository: repository, Team: teamCoordinate, Principal: principal}
		grant, found, err := tx.RoleGrant(ctx, grantKey, generationID)
		if err != nil {
			return err
		}
		if !found || grant.State != protocol.RoleGrantActive {
			result = InstallTargetResult{
				Refusal: InstallTargetRefusalMissingInstall,
				Message: fmt.Sprintf("no active installation was found for principal %s in team %s", principal, teamCoordinate),
			}
			return nil
		}

		if grant.App == nil {
			result = InstallTargetResult{
				Refusal: InstallTargetRefusalMissingInstall,
				Message: fmt.Sprintf("grant %s in team %s is not an app installation", grant.GrantID, teamCoordinate),
			}
			return nil
		}

		if grant.App.AppCoordinate != appCoordinate {
			result = InstallTargetResult{
				Refusal: InstallTargetRefusalAppMismatch,
				Message: fmt.Sprintf("installation app %s does not match requested app %s", grant.App.AppCoordinate, appCoordinate),
			}
			return nil
		}

		appKey, err := indexstore.AppRegistrationKeyForCoordinate(appCoordinate)
		if err != nil {
			return err
		}
		registration, found, err := tx.AppRegistration(ctx, appKey, generationID)
		if err != nil {
			return err
		}
		if !found {
			result = InstallTargetResult{
				Refusal: InstallTargetRefusalRevokedApp,
				Message: fmt.Sprintf("app registration %s was not found", appCoordinate),
			}
			return nil
		}
		if registration.Revoked() {
			result = InstallTargetResult{
				Refusal: InstallTargetRefusalRevokedApp,
				Message: fmt.Sprintf("app registration %s has been revoked", appCoordinate),
			}
			return nil
		}

		if grant.App.AppEventID != "" && grant.App.AppEventID != registration.EventID {
			result = InstallTargetResult{
				Refusal: InstallTargetRefusalAppMismatch,
				Message: fmt.Sprintf("installation app revision %s does not match current registration revision %s", grant.App.AppEventID, registration.EventID),
			}
			return nil
		}

		homepage := strings.TrimSpace(registration.App.HomepageURL)
		if homepage == "" {
			return apiError(CodeInternal, "the app registration declares no homepage URL")
		}
		if _, err := url.Parse(homepage); err != nil {
			return apiError(CodeInternal, "the app registration homepage URL is not valid")
		}
		result = InstallTargetResult{RedirectURL: homepage}
		return nil
	})
	if err != nil {
		return InstallTargetResult{}, err
	}
	return result, nil
}

func (d installTargetDeps) serveHTTP(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		writeErrorRefusal(writer, http.StatusMethodNotAllowed, CodeBadUserInput, "the install-target endpoint accepts GET")
		return
	}
	result, err := d.resolve(request.Context(), request, nil)
	if err != nil {
		apiErr, ok := err.(*Error)
		if !ok {
			apiErr = apiError(CodeInternal, "install-target resolution failed")
		}
		writeErrorRefusal(writer, httpStatusForCode(apiErr.Code), apiErr.Code, apiErr.Message)
		return
	}
	if result.Refusal != "" {
		writeRefusal(writer, result.Refusal, result.Message)
		return
	}
	writer.Header().Set("Location", result.RedirectURL)
	writer.WriteHeader(http.StatusFound)
}

func (s *Service) InstallTargetHandler() http.Handler {
	deps := installTargetDeps{
		store:         s.Store,
		authenticator: s.Server.deps.Authenticator,
		publicBaseURL: s.Config.PublicBaseURL,
	}
	return http.HandlerFunc(deps.serveHTTP)
}

func writeRefusal(writer http.ResponseWriter, refusal InstallTargetRefusal, message string) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("X-Install-Target-Refusal", string(refusal))
	writer.WriteHeader(http.StatusNotFound)
	body := fmt.Sprintf(`{"refusal":"%s","message":"%s"}`, refusal, escapeJSON(message))
	_, _ = writer.Write([]byte(body))
	_, _ = writer.Write([]byte("\n"))
}

func writeErrorRefusal(writer http.ResponseWriter, status int, code string, message string) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	body := fmt.Sprintf(`{"code":"%s","message":"%s"}`, escapeJSON(code), escapeJSON(message))
	_, _ = writer.Write([]byte(body))
	_, _ = writer.Write([]byte("\n"))
}

func escapeJSON(s string) string {
	builder := strings.Builder{}
	for _, r := range s {
		switch r {
		case '"':
			builder.WriteString(`\"`)
		case '\\':
			builder.WriteString(`\\`)
		case '\n':
			builder.WriteString(`\n`)
		case '\r':
			builder.WriteString(`\r`)
		case '\t':
			builder.WriteString(`\t`)
		default:
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

func httpStatusForCode(code string) int {
	switch code {
	case CodeBadUserInput:
		return http.StatusBadRequest
	case CodeUnauthenticated:
		return http.StatusUnauthorized
	case CodeForbidden:
		return http.StatusForbidden
	case CodeUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}
