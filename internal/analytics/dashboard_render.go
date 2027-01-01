package analytics

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/savedview"
	"github.com/chebizarro/nostrig/internal/viewquery"
)

// SchemaDashboardRenderV1 names one derived dashboard rendering. A render is
// a derivation like everything else in this package: the dashboard stores
// QUESTIONS, and every widget's answer is derived here, at render time, from
// retained canonical history — all widgets inside ONE transaction snapshot,
// so the whole rendering cites one shared evidence frontier.
//
// The render itself carries no facts digest of its own: each widget's result
// is the verifiable unit, carrying its family's own facts digest and
// verifier. The shared frontier is the union of the widgets' evidence,
// cited once.
const SchemaDashboardRenderV1 = "manifest.dashboard-render.v1"

// Dashboard refusal codes are stable machine-readable identifiers for why a
// widget produced no answer. They follow the cliapp.RefusalCode convention.
const (
	DashboardWidgetNoWindow          = "dashboard_widget_no_window"
	DashboardWidgetDerivationFailed  = "dashboard_widget_derivation_failed"
	DashboardWidgetWrongQuestionKind = "dashboard_widget_wrong_question_kind"
	DashboardWidgetNoRenderer        = "dashboard_widget_no_renderer"
	DashboardWidgetSavedViewNotFound = "dashboard_saved_view_not_found"
	DashboardWidgetSavedViewDeleted  = "dashboard_saved_view_deleted"
	DashboardWidgetEvaluationFailed  = "dashboard_evaluation_failed"
	DashboardWidgetEvaluationMissing = "dashboard_evaluation_requires_instant"
)

// MaxDashboardListRows bounds a saved-view list widget's rows. A dashboard
// tile is a summary, not a browser; the saved view itself answers the full
// question.
const MaxDashboardListRows = 50

// DashboardRenderRequest is one render question: the projected dashboard
// revision to render and an optional window override for the widgets whose
// stored question carries none.
type DashboardRenderRequest struct {
	Repository string
	Dashboard  protocol.DashboardV1
	// DashboardEventID pins the exact revision rendered.
	DashboardEventID string
	// WindowFrom and WindowTo override the window of widgets that stored no
	// window. A series widget with neither a stored window nor an override is
	// refused, stated per widget rather than guessed.
	WindowFrom int64
	WindowTo   int64
	// EvaluatedAt is the explicit instant saved-view widgets resolve relative
	// dates against. It is required when the dashboard carries one: a render
	// must never read the wall clock.
	EvaluatedAt int64
}

// DashboardWidgetResult is one widget's derived answer. Exactly one result
// field is set, matching the question kind; Refused states a widget that
// could not be derived and why, so one broken widget never hides the rest.
type DashboardWidgetResult struct {
	ID    string                         `json:"id"`
	Title string                         `json:"title"`
	Chart protocol.DashboardChartType    `json:"chart"`
	Kind  protocol.DashboardQuestionKind `json:"kind"`

	// Completeness declares this widget's own coverage; bounded_incomplete
	// names its gaps in the widget's own reasons.
	Completeness        indexstore.Completeness `json:"completeness"`
	CompletenessReasons []string                `json:"completeness_reasons,omitempty"`

	Series       *SeriesFacts   `json:"series,omitempty"`
	Velocity     *VelocityTrend `json:"velocity,omitempty"`
	Burnup       *BurnupFacts   `json:"burnup,omitempty"`
	ProjectTrend *ProjectTrend  `json:"project_trend,omitempty"`

	// ViewCount and ViewRows carry a saved-view widget's answer, pinned to
	// the exact view revision evaluated.
	ViewEventID       string   `json:"view_event_id,omitempty"`
	ViewCount         *int     `json:"view_count,omitempty"`
	ViewRows          []string `json:"view_rows,omitempty"`
	ViewRowsTruncated bool     `json:"view_rows_truncated,omitempty"`

	// Refused states why this widget produced no answer.
	RefusedCode string `json:"refused_code,omitempty"`
	Refused     string `json:"refused,omitempty"`
}

// DashboardRender is one complete rendering.
type DashboardRender struct {
	Schema           string `json:"schema"`
	Repository       string `json:"repository"`
	Dashboard        string `json:"dashboard"`
	DashboardEventID string `json:"dashboard_event_id"`
	Name             string `json:"name"`

	Completeness indexstore.Completeness `json:"completeness"`

	Widgets []DashboardWidgetResult `json:"widgets"`

	// EvidenceFrontier is the union of every widget's evidence, cited once:
	// every widget was derived from the same transaction snapshot, so this is
	// the one causal position the whole rendering was read at.
	EvidenceFrontier       []string `json:"evidence_frontier,omitempty"`
	EvidenceFrontierDigest string   `json:"evidence_frontier_digest"`
	EvidenceGeneration     string   `json:"evidence_generation,omitempty"`
}

// RenderDashboard derives every widget of one dashboard revision at one
// shared evidence frontier, in one transaction.
func RenderDashboard(ctx context.Context, store indexstore.Store, request DashboardRenderRequest) (DashboardRender, error) {
	if store == nil {
		return DashboardRender{}, fmt.Errorf("dashboard evidence is unavailable")
	}
	payload, err := protocol.CanonicalDashboardV1(request.Dashboard)
	if err != nil {
		return DashboardRender{}, err
	}
	if payload.Deleted() {
		return DashboardRender{}, fmt.Errorf("dashboard %s is deleted and renders nothing", payload.DashboardCoordinate)
	}
	if request.Repository == "" || payload.Repository != request.Repository {
		return DashboardRender{}, fmt.Errorf("dashboard %s is not anchored in repository %s", payload.DashboardCoordinate, request.Repository)
	}

	render := DashboardRender{
		Schema: SchemaDashboardRenderV1, Repository: request.Repository,
		Dashboard: payload.DashboardCoordinate, DashboardEventID: request.DashboardEventID,
		Name: payload.Name, Completeness: indexstore.CompletenessComplete,
	}
	var frontier []string

	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, request.Repository)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("repository %s has no active generation", request.Repository)
		}
		render.EvidenceGeneration = generation

		for _, widget := range payload.Widgets {
			result := renderWidget(ctx, tx, generation, request, widget)
			if result.Completeness != indexstore.CompletenessComplete || result.Refused != "" {
				render.Completeness = indexstore.CompletenessBoundedIncomplete
			}
			frontier = append(frontier, widgetFrontier(result)...)
			render.Widgets = append(render.Widgets, result)
		}
		return nil
	})
	if err != nil {
		return DashboardRender{}, err
	}
	render.EvidenceFrontier = sortedUnique(frontier)
	render.EvidenceFrontierDigest = protocol.FrontierDigest(render.EvidenceFrontier)
	return render, nil
}

// renderWidget derives one widget's answer inside the shared transaction. A
// widget that cannot be derived refuses itself, in the derivation's own
// words, and never fails the rest of the render.
func renderWidget(ctx context.Context, tx indexstore.ReadTx, generation string,
	request DashboardRenderRequest, widget protocol.DashboardWidgetV1) DashboardWidgetResult {
	result := DashboardWidgetResult{
		ID: widget.ID, Title: widget.Title, Chart: widget.Chart, Kind: widget.Question.Kind,
		Completeness: indexstore.CompletenessComplete,
	}
	refuse := func(code, msg string, err error) DashboardWidgetResult {
		result.RefusedCode = code
		result.Refused = msg
		if err != nil {
			result.Refused = err.Error()
		}
		result.Completeness = indexstore.CompletenessBoundedIncomplete
		result.CompletenessReasons = []string{"widget-refused:" + widget.ID}
		return result
	}
	windowFrom, windowTo := request.WindowFrom, request.WindowTo
	if widget.Question.Window != nil {
		windowFrom, windowTo = widget.Question.Window.From, widget.Question.Window.To
	}

	switch widget.Question.Kind {
	case protocol.DashboardQuestionSeries:
		if windowFrom <= 0 || windowTo <= windowFrom {
			return refuse(DashboardWidgetNoWindow, "", fmt.Errorf("widget %q stores no window; render it with an explicit --window override", widget.ID))
		}
		series, err := deriveSeriesInTx(ctx, tx, Request{
			Repository: request.Repository,
			Measure:    MeasureV1(widget.Question.Measure), Dimension: DimensionV1(widget.Question.Dimension),
			WindowFrom: windowFrom, WindowTo: windowTo, Bucket: BucketV1(widget.Question.Bucket),
		})
		if err != nil {
			return refuse(DashboardWidgetDerivationFailed, "", err)
		}
		result.Series = &series
		result.Completeness, result.CompletenessReasons = series.Completeness, series.CompletenessReasons
	case protocol.DashboardQuestionVelocityChain:
		trend, err := deriveVelocityTrendInTx(ctx, tx, VelocityRequest{Repository: request.Repository, Cycle: widget.Question.Cycle})
		if err != nil {
			return refuse(DashboardWidgetDerivationFailed, "", err)
		}
		result.Velocity = &trend
		result.Completeness, result.CompletenessReasons = trend.Completeness, trend.CompletenessReasons
	case protocol.DashboardQuestionBurnupCycle:
		burnup, err := deriveBurnupInTx(ctx, tx, BurnupRequest{
			Repository: request.Repository, Cycle: widget.Question.Cycle, Bucket: BucketV1(widget.Question.Bucket),
		})
		if err != nil {
			return refuse(DashboardWidgetDerivationFailed, "", err)
		}
		result.Burnup = &burnup
		result.Completeness, result.CompletenessReasons = burnup.Completeness, burnup.CompletenessReasons
	case protocol.DashboardQuestionProjectTrend, protocol.DashboardQuestionInitiativeTrend:
		trend, err := deriveProjectTrendInTx(ctx, tx, ProjectTrendRequest{
			Repository: request.Repository, Root: widget.Question.Project,
			Bucket: BucketV1(widget.Question.Bucket), WindowFrom: windowFrom, WindowTo: windowTo,
		})
		if err != nil {
			return refuse(DashboardWidgetDerivationFailed, "", err)
		}
		if widget.Question.Kind == protocol.DashboardQuestionInitiativeTrend && trend.Variant != protocol.ProjectVariantInitiative {
			return refuse(DashboardWidgetWrongQuestionKind, "", fmt.Errorf("widget %q asks an initiative-trend question about a %s", widget.ID, trend.Variant))
		}
		if widget.Question.Kind == protocol.DashboardQuestionProjectTrend && trend.Variant == protocol.ProjectVariantInitiative {
			return refuse(DashboardWidgetWrongQuestionKind, "", fmt.Errorf("widget %q asks a project-trend question about an initiative", widget.ID))
		}
		result.ProjectTrend = &trend
		result.Completeness, result.CompletenessReasons = trend.Completeness, trend.CompletenessReasons
	case protocol.DashboardQuestionSavedView:
		return renderSavedViewWidget(ctx, tx, generation, request, widget, result, refuse)
	default:
		return refuse(DashboardWidgetNoRenderer, "", fmt.Errorf("widget %q question kind %q has no renderer", widget.ID, widget.Question.Kind))
	}
	return result
}

// renderSavedViewWidget evaluates one saved-view reference through the landed
// evaluator, over the same transaction snapshot every other widget reads.
func renderSavedViewWidget(ctx context.Context, tx indexstore.ReadTx, generation string,
	request DashboardRenderRequest, widget protocol.DashboardWidgetV1,
	result DashboardWidgetResult, refuse func(code, msg string, err error) DashboardWidgetResult) DashboardWidgetResult {
	key, err := indexstore.SavedViewKeyForCoordinate(widget.Question.View)
	if err != nil {
		return refuse(DashboardWidgetDerivationFailed, "", err)
	}
	record, found, err := tx.SavedView(ctx, key, generation)
	if err != nil {
		return refuse(DashboardWidgetDerivationFailed, "", err)
	}
	if !found {
		return refuse(DashboardWidgetSavedViewNotFound, "", fmt.Errorf("saved view %s is not projected in this repository", widget.Question.View))
	}
	if record.Deleted() {
		return refuse(DashboardWidgetSavedViewDeleted, "", fmt.Errorf("saved view %s is deleted", widget.Question.View))
	}
	if request.EvaluatedAt <= 0 {
		return refuse(DashboardWidgetEvaluationMissing, "", fmt.Errorf("widget %q evaluates a saved view and requires an explicit evaluation instant", widget.ID))
	}
	tasks, err := listAllTasks(ctx, tx, generation, request.Repository)
	if err != nil {
		return refuse(DashboardWidgetDerivationFailed, "", err)
	}
	facts, err := viewquery.FactSnapshotFromRecords(ctx, tx, generation, request.Repository, tasks)
	if err != nil {
		return refuse(DashboardWidgetDerivationFailed, "", err)
	}
	limit := 0
	if widget.Question.Mode == protocol.DashboardViewList {
		limit = MaxDashboardListRows
	}
	evaluation, err := savedview.Evaluate(savedview.EvaluationInput{
		View: record.View, ViewEventID: record.EventID, Facts: facts, EvaluatedAt: request.EvaluatedAt,
	}, savedview.EvaluationOptions{AllowIncomplete: true, Limit: limit})
	if err != nil {
		return refuse(DashboardWidgetDerivationFailed, "", err)
	}
	result.ViewEventID = record.EventID
	if len(evaluation.UnknownTaskIDs) > 0 {
		result.Completeness = indexstore.CompletenessBoundedIncomplete
		for _, taskID := range evaluation.UnknownTaskIDs {
			result.CompletenessReasons = append(result.CompletenessReasons, "view-membership-unsettled:"+taskID)
		}
	}
	switch widget.Question.Mode {
	case protocol.DashboardViewCount:
		count := len(evaluation.Matches)
		result.ViewCount = &count
	case protocol.DashboardViewList:
		for _, match := range evaluation.Matches {
			result.ViewRows = append(result.ViewRows, match.TaskID)
		}
		result.ViewRowsTruncated = evaluation.Truncated
	}
	return result
}

// widgetFrontier gathers the evidence one widget's answer rests on, for the
// shared citation.
func widgetFrontier(result DashboardWidgetResult) []string {
	switch {
	case result.Series != nil:
		return result.Series.EvidenceFrontier
	case result.Velocity != nil:
		return result.Velocity.EvidenceFrontier
	case result.Burnup != nil:
		return result.Burnup.EvidenceFrontier
	case result.ProjectTrend != nil:
		return result.ProjectTrend.EvidenceFrontier
	case result.ViewEventID != "":
		return []string{result.ViewEventID}
	default:
		return nil
	}
}
