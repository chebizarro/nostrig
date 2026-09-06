package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	githubapi "github.com/chebizarro/nostrig/internal/github"
	gitlabapi "github.com/chebizarro/nostrig/internal/gitlab"
	"github.com/chebizarro/nostrig/internal/importinterchange"
	"github.com/spf13/cobra"
)

type forgeImportOptions struct {
	indexed       indexedReadOptions
	mutation      mutationOptions
	mappingPath   string
	journalPath   string
	policy        string
	policyEventID string
	owner         string
	tokenFile     string
	baseURL       string
	fetchTimeout  time.Duration
}

func defaultForgeImportOptions(baseURL string) forgeImportOptions {
	return forgeImportOptions{indexed: indexedReadOptions{timeout: indexedReadTimeout}, mutation: defaultMutationOptions(), baseURL: baseURL, fetchTimeout: 30 * time.Second}
}

func (o *forgeImportOptions) validate(cmd *cobra.Command) (importinterchange.Mapping, error) {
	if err := resolveIndexedReadOptions(cmd, &o.indexed); err != nil {
		return importinterchange.Mapping{}, err
	}
	if o.mutation.noWait {
		return importinterchange.Mapping{}, exitError(exitUsage, fmt.Errorf("--no-wait is not supported for imports"))
	}
	if o.indexed.repoAddr == "" || strings.TrimSpace(o.policy) == "" || strings.TrimSpace(o.policyEventID) == "" {
		return importinterchange.Mapping{}, exitError(exitUsage, fmt.Errorf("--repo-addr, --policy, and --policy-event-id are required"))
	}
	if o.owner == "" {
		parts := strings.SplitN(o.indexed.repoAddr, ":", 3)
		if len(parts) != 3 {
			return importinterchange.Mapping{}, exitError(exitUsage, fmt.Errorf("--owner is required when repository author cannot be derived"))
		}
		o.owner = strings.ToLower(parts[1])
	}
	if o.fetchTimeout <= 0 {
		return importinterchange.Mapping{}, exitError(exitUsage, fmt.Errorf("--fetch-timeout must be positive"))
	}
	file, err := os.Open(o.mappingPath)
	if err != nil {
		return importinterchange.Mapping{}, fmt.Errorf("open mapping: %w", err)
	}
	defer file.Close()
	return importinterchange.DecodeMapping(file)
}

func addForgeImportFlags(cmd *cobra.Command, opts *forgeImportOptions, provider string) {
	cmd.Flags().StringVar(&opts.mappingPath, "mapping", "", "State mapping JSON (required)")
	cmd.Flags().StringVar(&opts.journalPath, "journal", "", "Operational resume journal path")
	cmd.Flags().StringVar(&opts.indexed.repoAddr, "repo-addr", opts.indexed.repoAddr, "Canonical repository selector; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.indexed.indexDB, "index-db", opts.indexed.indexDB, "Read-only SQLite index used for preflight; defaults to MANIFEST_INDEX_DB")
	cmd.Flags().DurationVar(&opts.indexed.timeout, "index-timeout", opts.indexed.timeout, "Bound for indexed preflight reads")
	cmd.Flags().StringVar(&opts.policy, "policy", "", "Current repository policy coordinate")
	cmd.Flags().StringVar(&opts.policyEventID, "policy-event-id", "", "Current signed policy event ID")
	cmd.Flags().StringVar(&opts.owner, "owner", "", "Repository memory owner; defaults to repository coordinate author")
	cmd.Flags().StringVar(&opts.tokenFile, provider+"-token-file", "", "Owner-only file containing the read token")
	cmd.Flags().StringVar(&opts.baseURL, provider+"-url", opts.baseURL, "Configured API origin")
	cmd.Flags().DurationVar(&opts.fetchTimeout, "fetch-timeout", opts.fetchTimeout, "Bound for the provider snapshot fetch")
	addMutationFlags(cmd, &opts.mutation)
	_ = cmd.MarkFlagRequired("mapping")
	_ = cmd.MarkFlagRequired(provider + "-token-file")
}

func newGitHubImportCmd() *cobra.Command {
	opts := defaultForgeImportOptions("https://api.github.com")
	var repository, state string
	cmd := &cobra.Command{Use: "github", Short: "Import one read-only GitHub issue snapshot", RunE: func(cmd *cobra.Command, _ []string) error {
		mapping, err := opts.validate(cmd)
		if err != nil {
			return err
		}
		parts := strings.Split(strings.Trim(repository, "/"), "/")
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return exitError(exitUsage, fmt.Errorf("--repo must be owner/repository"))
		}
		token, err := githubapi.ReadTokenFile(opts.tokenFile)
		if err != nil {
			return err
		}
		client, err := githubapi.NewClient(opts.baseURL, token, nil)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), opts.fetchTimeout)
		defer cancel()
		result, err := importinterchange.FetchGitHubSnapshot(ctx, client, parts[0], parts[1], state, mapping)
		if err != nil {
			return err
		}
		source := "github:" + parts[0] + "/" + parts[1]
		return executeInterchangeDocument(cmd, &opts.indexed, opts.mutation, result.Document, mapping, source, opts.journalPath, opts.policy, opts.policyEventID, opts.owner, &result, "manifest.import-github.v1")
	}}
	cmd.Flags().StringVar(&repository, "repo", "", "GitHub owner/repository")
	cmd.Flags().StringVar(&state, "state", "all", "Issue state: all, open, or closed")
	addForgeImportFlags(cmd, &opts, "github")
	_ = cmd.MarkFlagRequired("repo")
	return cmd
}

func newGitLabImportCmd() *cobra.Command {
	opts := defaultForgeImportOptions("https://gitlab.com")
	var project string
	cmd := &cobra.Command{Use: "gitlab", Short: "Import one read-only GitLab issue snapshot", RunE: func(cmd *cobra.Command, _ []string) error {
		mapping, err := opts.validate(cmd)
		if err != nil {
			return err
		}
		project = strings.Trim(strings.TrimSpace(project), "/")
		if project == "" || !strings.Contains(project, "/") {
			return exitError(exitUsage, fmt.Errorf("--project must be a namespace/project path"))
		}
		token, err := gitlabapi.ReadTokenFile(opts.tokenFile)
		if err != nil {
			return err
		}
		client, err := gitlabapi.NewClient(opts.baseURL, token, nil)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), opts.fetchTimeout)
		defer cancel()
		result, err := importinterchange.FetchGitLabSnapshot(ctx, client, project, mapping)
		if err != nil {
			return err
		}
		return executeInterchangeDocument(cmd, &opts.indexed, opts.mutation, result.Document, mapping, "gitlab:"+project, opts.journalPath, opts.policy, opts.policyEventID, opts.owner, &result, "manifest.import-gitlab.v1")
	}}
	cmd.Flags().StringVar(&project, "project", "", "GitLab namespace/project path")
	addForgeImportFlags(cmd, &opts, "gitlab")
	_ = cmd.MarkFlagRequired("project")
	return cmd
}
