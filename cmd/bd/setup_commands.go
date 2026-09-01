package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/workspace"
	"github.com/spf13/cobra"
)

// newSetupCmd initializes a Manifest workspace.
//
// A .beads directory only hints at the initialization root. Its contents are
// never imported implicitly: a projection is not task authority, and silently
// materializing it would fabricate signed history that never existed.
func newSetupCmd(options *globalOptions) *cobra.Command {
	var repoAddr, signerRef, indexPath string
	var relays []string
	var force bool

	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Initialize a Manifest workspace and local index",
		Args:  noArgs(),
	}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		start, err := os.Getwd()
		if err != nil {
			return bdcompat.UsageError("setup", "cwd_unavailable", err)
		}
		// A Beads marker selects the root when no Manifest workspace exists,
		// so setup lands beside an existing projection rather than nesting.
		hintRoot := ""
		if _, discoverErr := workspace.Discover(start); errors.Is(discoverErr, workspace.ErrWorkspaceNotFound) {
			if hint, hintErr := workspace.DiscoverBeadsHint(start); hintErr == nil {
				hintRoot = hint.Root
			}
		}
		if hintRoot != "" {
			start = hintRoot
		}

		result, err := options.runtime().Setup(cmd.Context(), cliapp.SetupRequest{
			StartDir: start, RepositoryAddr: repoAddr, Relays: relays,
			SignerRef: signerRef, IndexPath: indexPath, Force: force,
		})
		if err != nil {
			return bdcompat.WithCommand("setup", err)
		}

		payload := map[string]any{
			"status": result.Status, "root": result.Root, "config_path": result.ConfigPath,
			"repository_addr": result.RepositoryAddr, "relays": result.Relays,
			"index_path": result.IndexPath, "index_schema_version": result.IndexSchema,
			"search_mode": result.SearchMode, "signer_configured": result.SignerConfigured,
			"guidance":   bdcompat.AgentGuidance(),
			"next_steps": bdcompat.SetupNextSteps(),
		}
		if hintRoot != "" {
			payload["beads_hint_root"] = hintRoot
		}
		return emit(cmd, options, "setup", payload, func(w io.Writer) error {
			rows := [][2]string{
				{"status", result.Status}, {"root", result.Root},
				{"config_path", result.ConfigPath}, {"index_path", result.IndexPath},
				{"search_mode", result.SearchMode},
				{"signer_configured", boolCell(result.SignerConfigured)},
			}
			for _, row := range rows {
				if _, err := fmt.Fprintf(w, "%s\t%s\n", row[0], cell(row[1])); err != nil {
					return err
				}
			}
			return writeSteps(w, bdcompat.SetupNextSteps())
		})
	}
	flags := cmd.Flags()
	flags.StringVar(&repoAddr, "repo-addr", "", "Canonical repository address (30617:<owner>:<repo-id>)")
	flags.StringArrayVar(&relays, "relay", nil, "Relay websocket URL (repeatable)")
	flags.StringVar(&signerRef, "signer-ref", "", "Non-secret signer reference env:MANIFEST_*")
	flags.StringVar(&indexPath, "index-db", "", "Workspace-local SQLite index path")
	flags.BoolVar(&force, "force", false, "Replace a different existing workspace configuration")
	return cmd
}

// newOnboardCmd validates the workspace and prints deterministic next steps.
//
// It writes no external Beads configuration: onboarding an agent means telling
// it how Manifest works, not reshaping the repository to look like Beads.
func newOnboardCmd(options *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "onboard",
		Short: "Validate the workspace and print Manifest agent onboarding steps",
		Args:  noArgs(),
	}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		checks := []map[string]any{}
		ready := true
		record := func(name string, ok bool, detail string) {
			checks = append(checks, map[string]any{"check": name, "ok": ok, "detail": detail})
			if !ok {
				ready = false
			}
		}

		config, configErr := options.resolveWorkspace(cmd)
		if configErr != nil {
			// A missing workspace is the normal pre-setup state, so onboarding
			// reports it as an actionable step rather than failing outright.
			record("workspace", false, configErr.Error())
			payload := map[string]any{
				"ready": false, "checks": checks,
				"guidance": bdcompat.AgentGuidance(), "steps": bdcompat.OnboardingSteps(),
			}
			return emit(cmd, options, "onboard", payload, func(w io.Writer) error {
				return writeOnboard(w, checks, bdcompat.OnboardingSteps())
			})
		}

		record("workspace", config.Workspace != nil, workspaceDetail(config))
		record("repository", strings.TrimSpace(config.RepositoryAddr) != "",
			"repository coordinate resolved from flags, environment, or workspace")
		record("signer_reference", strings.TrimSpace(config.SignerRef) != "",
			"MANIFEST_SIGNER_REF or workspace signer_ref must name a signer; bd exposes no secret flags")
		record("relays", len(config.Relays) > 0, "at least one relay is required to publish mutations")
		record("index", indexReadable(config.IndexPath), "local index must exist; run manifest sync to populate it")
		if config.BeadsHint != nil {
			record("beads_projection", true,
				"a .beads projection was detected; it is compatibility output and is never read as task authority")
		}

		payload := map[string]any{
			"ready": ready, "checks": checks,
			"guidance": bdcompat.AgentGuidance(), "steps": bdcompat.OnboardingSteps(),
		}
		if err := emit(cmd, options, "onboard", payload, func(w io.Writer) error {
			return writeOnboard(w, checks, bdcompat.OnboardingSteps())
		}); err != nil {
			return err
		}
		if !ready {
			return bdcompat.WithCommand("onboard", cliapp.Incomplete("onboarding_incomplete",
				"complete the reported steps and rerun bd onboard",
				fmt.Errorf("workspace is not fully configured")))
		}
		return nil
	}
	return cmd
}

func workspaceDetail(config bdcompat.ResolvedConfig) string {
	if config.Workspace == nil {
		return "no .manifest workspace was discovered; run bd setup"
	}
	return "workspace at " + config.Workspace.Root
}

func indexReadable(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func writeOnboard(w io.Writer, checks []map[string]any, steps []bdcompat.GuidanceStep) error {
	if _, err := fmt.Fprintln(w, "check\tok\tdetail"); err != nil {
		return err
	}
	for _, check := range checks {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\n",
			check["check"], boolCell(check["ok"].(bool)), cell(fmt.Sprint(check["detail"]))); err != nil {
			return err
		}
	}
	if err := writeGuidance(w, bdcompat.AgentGuidance().Facts); err != nil {
		return err
	}
	return writeSteps(w, steps)
}

func writeSteps(w io.Writer, steps []bdcompat.GuidanceStep) error {
	for _, step := range steps {
		if _, err := fmt.Fprintf(w, "step\t%s\t%s\t%s\n",
			step.Name, cell(step.Command), cell(step.Detail)); err != nil {
			return err
		}
	}
	return nil
}
