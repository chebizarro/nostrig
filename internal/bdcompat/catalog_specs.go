package bdcompat

// commandSpecs is the frozen bd 1.0.3 disposition matrix. Adding a bd command
// without a row here makes it an unknown command (ExitUsage), never a silently
// simulated one. Rows are grouped in the same order as the design plan.
//
// ServiceOperation values are stable taskfabric CLI operations and are asserted
// against the landed method registry by a contract test. Read-only rows carry a
// SharedService name only, because reads never traverse the mutation path.
//
// Every mutation that names an existing task must resolve that task's current
// revision before it can sign anything, and it refuses with ExitIncomplete
// rather than basing a mutation on unproven evidence. Those rows therefore all
// list ExitIncomplete. The rows that do not (create, mol pour, remember) resolve
// no base revision: there is nothing to prove incomplete. This is asserted
// mechanically by TestEveryRevisionResolvingMutationListsExitIncomplete.
func commandSpecs() []CommandSpec {
	specs := make([]CommandSpec, 0, 64)
	specs = append(specs, taskCoreSpecs()...)
	specs = append(specs, lifecycleSpecs()...)
	specs = append(specs, graphSpecs()...)
	specs = append(specs, annotationSpecs()...)
	specs = append(specs, historySpecs()...)
	specs = append(specs, memorySpecs()...)
	specs = append(specs, compositionSpecs()...)
	specs = append(specs, hygieneSpecs()...)
	specs = append(specs, interchangeSpecs()...)
	specs = append(specs, stubSpecs()...)
	return specs
}

func taskCoreSpecs() []CommandSpec {
	return []CommandSpec{
		{
			Path: []string{"create"}, Summary: "Create a task through a signed coordinated mutation",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.Create", ServiceOperation: "task-create",
			NativeAlternative: "manifest task create", OutputModes: []OutputMode{OutputText, OutputJSON},
			// ExitConflict is reachable through --id: a requested display alias
			// is an authoritative name, and a name another task already holds is
			// refused rather than quietly replaced with a generated one.
			// ExitIncomplete is reachable through the relays: a coordinated
			// mutation waits for an authoritative answer, and an outage that
			// leaves no relay able to prove one establishes nothing about
			// whether the mutation happened (nostrig-kzp).
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitIncomplete},
			Divergence: "Manifest generates the canonical ID; a supplied bd-style ID is requested as a display alias only, and must be a root display alias the repository has not already reserved.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"show"}, Summary: "Show one task from the local index",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskReads.Show",
			NativeAlternative: "manifest task show", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitNotFound, ExitIncomplete},
			Divergence: "Layout is Manifest's; no byte compatibility with bd show is claimed.",
			Item:       ItemReads,
		},
		{
			Path: []string{"list"}, Summary: "List tasks from the local index",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskReads.List",
			NativeAlternative: "manifest task list", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitIncomplete},
			Item:      ItemReads,
		},
		{
			Path: []string{"search"}, Summary: "Search tasks lexically in the local index",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskReads.Search",
			NativeAlternative: "manifest task search", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitIncomplete},
			Divergence: "Lexical search only; no semantic embedding search is claimed.",
			Item:       ItemReads,
		},
		{
			Path: []string{"count"}, Summary: "Count tasks matching a filter",
			Disposition: DispositionAlias, SharedService: "cliapp.TaskReads.List",
			NativeAlternative: "manifest task count", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitIncomplete},
			Item:      ItemReads,
		},
		{
			Path: []string{"update"}, Summary: "Update task fields through a signed coordinated mutation",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.Update", ServiceOperation: "task-update",
			NativeAlternative: "manifest task update", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "A stale revision is never retried automatically; the conflict is reported to the caller.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"claim"}, Summary: "Claim a task through coordinated leasing",
			Disposition: DispositionAlias, SharedService: "cliapp.TaskMutations.Claim", ServiceOperation: "task-claim",
			NativeAlternative: "manifest task claim", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "Requires online coordination; it is never a local state edit.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"close"}, Summary: "Close a task",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.Close", ServiceOperation: "task-close",
			NativeAlternative: "manifest task close", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "Close policy remains authoritative on the coordinator.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"reopen"}, Summary: "Reopen a closed task",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.Lifecycle", ServiceOperation: "task-reopen",
			NativeAlternative: "manifest task reopen", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Item:      ItemMutations,
		},
	}
}

func lifecycleSpecs() []CommandSpec {
	return []CommandSpec{
		{
			Path: []string{"delete"}, Summary: "Recoverably delete a task",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.Lifecycle", ServiceOperation: "task-delete",
			NativeAlternative: "manifest task delete", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "Deletion is a recoverable state change; erasure from public relays is not claimed.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"restore"}, Summary: "Restore a deleted task",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.Lifecycle", ServiceOperation: "task-restore",
			NativeAlternative: "manifest task restore", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Item:      ItemMutations,
		},
		{
			Path: []string{"purge"}, Summary: "Purge a deleted task with a recorded reason",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.Lifecycle", ServiceOperation: "task-purge",
			NativeAlternative: "manifest task purge", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "Requires an explicit reason and a privileged role.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"defer"}, Summary: "Defer a task until an RFC3339 deadline",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.Lifecycle", ServiceOperation: "task-defer",
			NativeAlternative: "manifest task defer", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitUsage, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "--until is required and must be RFC3339; bd's loose date parsing is not emulated.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"undefer"}, Summary: "Undefer a deferred task",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.Lifecycle", ServiceOperation: "task-undefer",
			NativeAlternative: "manifest task undefer", OutputModes: []OutputMode{OutputText, OutputJSON},
			// ExitUsage is reachable through --status: leaving a deferral is a
			// choice of destination, and a terminal one is refused before signing.
			ExitCodes:  []int{ExitSuccess, ExitUsage, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "Restores an open task by default: nothing records the status a task held before it was deferred, so --status names another non-terminal destination when the caller knows it.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"supersede"}, Summary: "Supersede one task with another",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.Supersede", ServiceOperation: "task-supersede",
			NativeAlternative: "manifest task supersede", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "Both canonical IDs are reported; the link is revision-bound.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"pin"}, Summary: "Pin or unpin a task",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.Lifecycle", ServiceOperation: "task-pin|task-unpin",
			NativeAlternative: "manifest task pin", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "Pinned is orthogonal to status and never replaces it.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"hook"}, Summary: "Hook or unhook a task",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.Lifecycle", ServiceOperation: "task-hook|task-unhook",
			NativeAlternative: "manifest task hook", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "Hooked is orthogonal to status and never replaces it.",
			Item:       ItemMutations,
		},
	}
}

func graphSpecs() []CommandSpec {
	return []CommandSpec{
		{
			Path: []string{"ready"}, Summary: "List ready tasks, optionally with --explain reasons",
			Disposition: DispositionImplement, SharedService: "cliapp.DependencyReads.Ready",
			NativeAlternative: "manifest task ready --explain", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitIncomplete},
			Divergence: "Index-backed proof only; there is no legacy V2 relay fallback in the compatibility shell.",
			Item:       ItemReads,
		},
		{
			Path: []string{"dep", "add"}, Summary: "Add a dependency edge",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.AddEdges", ServiceOperation: "task-update",
			NativeAlternative: "manifest task update --add-edge", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "Default edge type is blocks; cycle and policy rejection remain authoritative on the coordinator.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"dep", "remove"}, Summary: "Remove a dependency edge",
			Disposition: DispositionImplement, SharedService: "cliapp.TaskMutations.RemoveEdges", ServiceOperation: "task-update",
			NativeAlternative: "manifest task update --remove-edge-id", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitNotFound, ExitIncomplete},
			Divergence: "An ambiguous target/type match fails closed instead of removing an arbitrary edge.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"dep", "tree"}, Summary: "Inspect the dependency tree around a task",
			Disposition: DispositionImplement, SharedService: "dependency.InspectTree",
			NativeAlternative: "manifest task show plus manifest swarm validate", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitIncomplete},
			Divergence: "No dedicated native command exists; both surfaces share the graph snapshot inspector.",
			Item:       ItemReads,
		},
		{
			Path: []string{"dep", "cycles"}, Summary: "Report dependency cycles",
			Disposition: DispositionImplement, SharedService: "dependency.FindCycles",
			NativeAlternative: "manifest swarm validate", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitIncomplete},
			Divergence: "No dedicated native command exists; both surfaces share the cycle inspector.",
			Item:       ItemReads,
		},
	}
}

func annotationSpecs() []CommandSpec {
	return []CommandSpec{
		{
			Path: []string{"comment", "add"}, Summary: "Add a comment to a task",
			Disposition: DispositionImplement, SharedService: "cliapp.CommentMutations.Add", ServiceOperation: "task-comment-add",
			NativeAlternative: "manifest task comment add", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Item:      ItemMutations,
		},
		{
			Path: []string{"comment", "list"}, Summary: "List indexed comments for a task",
			Disposition: DispositionImplement, SharedService: "cliapp.CommentReads.List",
			NativeAlternative: "manifest task comment list", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitIncomplete},
			Item:      ItemReads,
		},
		{
			Path: []string{"note"}, Summary: "Append an immutable note to a task",
			Disposition: DispositionAlias, SharedService: "cliapp.CommentMutations.AddNote", ServiceOperation: "task-note-add",
			NativeAlternative: "manifest task note", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "Notes are append-only; bd edit and delete flags are rejected as usage errors.",
			Item:       ItemMutations,
		},
	}
}

func historySpecs() []CommandSpec {
	return []CommandSpec{
		{
			Path: []string{"history"}, Summary: "Show the indexed timeline for a task",
			Disposition: DispositionImplement, SharedService: "history.Service.Timeline",
			NativeAlternative: "manifest task history", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitIncomplete},
			Item:      ItemReads,
		},
		{
			Path: []string{"diff"}, Summary: "Diff two task revisions or local against relay",
			Disposition: DispositionImplement, SharedService: "history.Service.Diff",
			NativeAlternative: "manifest task diff", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitUsage, ExitNotFound, ExitIncomplete},
			Divergence: "--from/--to and --local-vs-relay remain mutually exclusive, matching the native command.",
			Item:       ItemReads,
		},
		{
			Path: []string{"duplicates"}, Summary: "List recorded duplicate links for a task",
			Disposition: DispositionImplement, SharedService: "cliapp.HistoryReads.DirectDuplicates",
			NativeAlternative: "manifest task duplicates", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitNotFound, ExitIncomplete},
			Item:      ItemReads,
		},
		{
			Path: []string{"find-duplicates"}, Summary: "Score likely duplicate task pairs lexically",
			Disposition: DispositionImplement, SharedService: "cliapp.HistoryReads.LexicalDuplicates",
			NativeAlternative: "manifest task find-duplicates", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitIncomplete},
			Divergence: "Deterministic lexical scoring only; semantic embeddings are not claimed.",
			Item:       ItemReads,
		},
	}
}

func memorySpecs() []CommandSpec {
	return []CommandSpec{
		{
			Path: []string{"remember"}, Summary: "Append a signed durable memory",
			Disposition: DispositionImplement, SharedService: "cliapp.MemoryMutations.Remember", ServiceOperation: "memory-remember",
			NativeAlternative: "manifest memory remember", OutputModes: []OutputMode{OutputText, OutputJSON},
			// ExitIncomplete covers a relay outage during the coordinated
			// exchange (nostrig-kzp).
			ExitCodes: []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Item:      ItemMutations,
		},
		{
			Path: []string{"memories"}, Summary: "List durable memories",
			Disposition: DispositionAlias, SharedService: "cliapp.MemoryReads.List", ServiceOperation: "memory-list",
			NativeAlternative: "manifest memory list", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitTimeout, ExitIncomplete},
			Divergence: "The native nostrig.memories.v1 payload is carried inside the compatibility result envelope.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"recall"}, Summary: "Recall one durable memory by key",
			Disposition: DispositionImplement, SharedService: "cliapp.MemoryReads.Recall", ServiceOperation: "memory-recall",
			NativeAlternative: "manifest memory recall", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitConflict, ExitTimeout, ExitNotFound, ExitIncomplete},
			Item:      ItemMutations,
		},
		{
			Path: []string{"forget"}, Summary: "Tombstone a durable memory",
			Disposition: DispositionImplement, SharedService: "cliapp.MemoryMutations.Forget", ServiceOperation: "memory-forget",
			NativeAlternative: "manifest memory forget", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitNotFound, ExitRejected, ExitIncomplete},
			Divergence: "Forget recalls first and then writes a causal tombstone; nothing is deleted locally.",
			Item:       ItemMutations,
		},
		{
			Path: []string{"prime"}, Summary: "Emit Manifest agent guidance and primed memory context",
			Disposition: DispositionImplement, SharedService: "cliapp.MemoryReads.Prime", ServiceOperation: "memory-prime",
			NativeAlternative: "manifest memory prime", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitTimeout, ExitIncomplete},
			Divergence: "Guidance is Manifest-specific; the default context budget is 2048 tokens and --no-memory skips the query.",
			Item:       ItemMutations,
		},
	}
}

func compositionSpecs() []CommandSpec {
	return []CommandSpec{
		{
			Path: []string{"cook"}, Summary: "Cook a local formula into a deterministic proto",
			Disposition: DispositionAlias, SharedService: "formula.Cook",
			NativeAlternative: "manifest molecule cook", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitUsage, ExitConflict},
			Divergence: "Cooking a local formula needs no workspace; a published coordinate or the " +
				"default proto store resolves one on demand.",
			NoWorkspace: true,
			Item:        ItemComposition,
		},
		{
			Path: []string{"mol", "pour"}, Summary: "Instantiate a molecule run from a proto",
			Disposition: DispositionAlias, SharedService: "cliapp.MoleculeMutations.Pour", ServiceOperation: "molecule-pour",
			NativeAlternative: "manifest molecule pour", OutputModes: []OutputMode{OutputText, OutputJSON},
			// ExitConflict covers a proto artifact that cannot be resolved or
			// decoded: the pour carries the artifact itself, so it is read before
			// anything is signed. ExitIncomplete covers a relay outage during the
			// coordinated exchange (nostrig-kzp).
			ExitCodes:  []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "Pours a persistent molecule; a bounded wisp with a TTL is the native surface, which bd has no vocabulary for. The proto artifact is decoded locally so the pour carries it and its own category.",
			Item:       ItemComposition,
		},
		{
			Path: []string{"mol", "show"}, Summary: "Read an indexed molecule run",
			Disposition: DispositionAlias, SharedService: "cliapp.MoleculeReads.Show",
			NativeAlternative: "manifest molecule show", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitNotFound, ExitIncomplete},
			Item:      ItemComposition,
		},
		{
			Path: []string{"mol", "bond"}, Summary: "Bond molecules (no landed Manifest backend)",
			Disposition:    DispositionStub,
			OutputModes:    []OutputMode{OutputNone, OutputJSON},
			ExitCodes:      []int{ExitNotImplemented},
			StubDiagnostic: "mol bond is not implemented: Manifest has no molecule bonding backend",
			StubRemediation: "compose work with formula components and manifest molecule pour; " +
				"Manifest will not invent bonding semantics",
			NativeAlternative: "manifest formula validate plus manifest molecule pour",
			Item:              ItemContract,
		},
		{
			Path: []string{"mol", "distill"}, Summary: "Distill molecules (no landed Manifest backend)",
			Disposition:       DispositionStub,
			OutputModes:       []OutputMode{OutputNone, OutputJSON},
			ExitCodes:         []int{ExitNotImplemented},
			StubDiagnostic:    "mol distill is not implemented: Manifest has no molecule distillation backend",
			StubRemediation:   "inspect the run with manifest molecule show and promote or burn it explicitly",
			NativeAlternative: "manifest molecule show, manifest molecule promote, manifest molecule burn",
			Item:              ItemContract,
		},
	}
}

func hygieneSpecs() []CommandSpec {
	rows := []struct {
		name    string
		summary string
		service string
		native  string
	}{
		{"stale", "Report stale tasks", "hygiene.Service.Stale", "manifest stale"},
		{"orphans", "Report tasks with broken dependencies", "hygiene.Service.Orphans", "manifest orphans"},
		{"lint", "Report task convention findings", "hygiene.Service.Lint", "manifest lint"},
		{"doctor", "Report workspace diagnostics", "cliapp.Hygiene.Doctor", "manifest doctor"},
		{"stats", "Report task statistics", "hygiene.Service.Stats", "manifest stats"},
		{"preflight", "Run the pre-review hygiene bundle", "hygiene.Service.Preflight", "manifest preflight"},
	}
	specs := make([]CommandSpec, 0, len(rows))
	for _, row := range rows {
		specs = append(specs, CommandSpec{
			Path: []string{row.name}, Summary: row.summary,
			Disposition: DispositionImplement, SharedService: row.service,
			NativeAlternative: row.native, OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitIncomplete, ExitHygiene},
			Divergence: "An authoritative hygiene failure prints its report on stdout and then exits " +
				"with the distinct hygiene code.",
			Item: ItemReads,
		})
	}
	return specs
}

func interchangeSpecs() []CommandSpec {
	return []CommandSpec{
		{
			Path: []string{"export"}, Summary: "Export the Beads interchange projection as JSONL",
			Disposition: DispositionAlias, SharedService: "beads.Export",
			NativeAlternative: "manifest export", OutputModes: []OutputMode{OutputJSONL, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitIncomplete},
			Divergence: "Streaming JSONL is emitted in both modes; no private bd wire or database format is claimed.",
			Item:       ItemComposition,
		},
		{
			Path: []string{"import"}, Summary: "Import a Beads interchange file through signed mutations",
			Disposition: DispositionAlias, SharedService: "beads.Import", ServiceOperation: "beads-import-plan|beads-import-apply",
			NativeAlternative: "manifest import beads", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitConflict, ExitTimeout, ExitRejected, ExitIncomplete},
			Divergence: "Import is a batch of signed per-operation mutations; a partial failure is reported with " +
				"completed and rejected counts rather than implying a rollback.",
			Item: ItemComposition,
		},
		{
			Path: []string{"setup"}, Summary: "Initialize or report a Manifest workspace",
			Disposition: DispositionImplement, SharedService: "cliapp.Workspace.Initialize",
			NativeAlternative: "manifest init", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes:  []int{ExitSuccess, ExitUsage},
			Divergence: "Never imports .beads/issues.jsonl implicitly; the projection is output, not authority.",
			// setup creates the workspace, so it cannot require one first.
			NoWorkspace: true,
			Item:        ItemComposition,
		},
		{
			Path: []string{"onboard"}, Summary: "Print Manifest agent onboarding steps",
			Disposition: DispositionAlias, SharedService: "cliapp.Workspace.Validate",
			NativeAlternative: "manifest workspace show", OutputModes: []OutputMode{OutputText, OutputJSON},
			ExitCodes: []int{ExitSuccess, ExitIncomplete},
			Divergence: "Writes no external Beads configuration; an unconfigured workspace is reported " +
				"as actionable steps rather than a hard failure.",
			// onboard diagnoses a missing workspace, so it must run without one.
			NoWorkspace: true,
			Item:        ItemComposition,
		},
	}
}

func stubSpecs() []CommandSpec {
	rows := []struct {
		path        []string
		summary     string
		diagnostic  string
		remediation string
		native      string
	}{
		{
			path: []string{"dolt"}, summary: "Dolt database operations (not applicable to Manifest)",
			diagnostic:  "dolt is N/A: Manifest state is signed Nostr events on relays, not a Dolt database",
			remediation: "use manifest sync and manifest daemon to reconcile relay state into the local index",
			native:      "manifest sync, manifest daemon",
		},
		{
			path: []string{"squash"}, summary: "Squash history (no landed Manifest backend)",
			diagnostic:  "squash is not implemented: Manifest has no relay-history compaction backend",
			remediation: "durable signed history is retained; use manifest task history to inspect it",
			native:      "manifest task history",
		},
		{
			path: []string{"compact"}, summary: "Compact closed issues (no landed Manifest backend)",
			diagnostic:  "compact is not implemented: the compatibility shell does not delete durable evidence",
			remediation: "close or archive tasks instead; signed history remains addressable",
			native:      "manifest task close, manifest task archive",
		},
		{
			path: []string{"gc"}, summary: "Garbage collect (no landed Manifest backend)",
			diagnostic:  "gc is not implemented: the compatibility shell does not delete durable evidence",
			remediation: "rebuild the local index with manifest sync if it is stale",
			native:      "manifest sync",
		},
		{
			path: []string{"prune"}, summary: "Prune records (no landed Manifest backend)",
			diagnostic:  "prune is not implemented: the compatibility shell does not delete durable evidence",
			remediation: "use manifest task delete and manifest task purge, which are signed and coordinated",
			native:      "manifest task delete, manifest task purge",
		},
		{
			path: []string{"human"}, summary: "Human decision queue (no landed Manifest backend)",
			diagnostic:  "human is not implemented: Manifest has no human decision queue backend",
			remediation: "use molecule gates, which carry a signed decision record",
			native:      "manifest molecule gate respond",
		},
		{
			path: []string{"ship"}, summary: "Ship capabilities across projects (no landed Manifest backend)",
			diagnostic:  "ship is not implemented: Manifest has no cross-project capability shipment backend",
			remediation: "publish a formula and pour it in the target workspace instead",
			native:      "manifest formula publish, manifest molecule pour",
		},
		{
			path: []string{"label", "group"}, summary: "Label grouping (no landed Manifest backend)",
			diagnostic:  "label group is not implemented: Manifest has ordinary labels but no label grouping semantics",
			remediation: "set labels with bd update --label and filter with bd list --label",
			native:      "manifest task update --label",
		},
		{
			path: []string{"label", "propagate"}, summary: "Label propagation (no landed Manifest backend)",
			diagnostic:  "label propagate is not implemented: Manifest has no label propagation semantics",
			remediation: "set labels explicitly per task; propagation would create unsigned derived state",
			native:      "manifest task update --label",
		},
		{
			path: []string{"sync"}, summary: "Dolt-style sync (use Manifest relay sync instead)",
			diagnostic:  "bd sync is not implemented: there is no Dolt remote to push or pull",
			remediation: "reconcile relay state into the local index with manifest sync or manifest daemon",
			native:      "manifest sync, manifest daemon",
		},
	}
	specs := make([]CommandSpec, 0, len(rows))
	for _, row := range rows {
		specs = append(specs, CommandSpec{
			Path: row.path, Summary: row.summary,
			Disposition:       DispositionStub,
			OutputModes:       []OutputMode{OutputNone, OutputJSON},
			ExitCodes:         []int{ExitNotImplemented},
			StubDiagnostic:    row.diagnostic,
			StubRemediation:   row.remediation,
			NativeAlternative: row.native,
			Item:              ItemContract,
		})
	}
	return specs
}
