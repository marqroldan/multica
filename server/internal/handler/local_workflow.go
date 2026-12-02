package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const localWorkflowMaxBytes = 1 << 20

var errInvalidLocalWorkflow = errors.New("invalid workflow source")
var localWorkflowTimestamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

type localWorkflow struct {
	SourceRevision string              `json:"source_revision"`
	ObservedAt     string              `json:"observed_at"`
	Goals          []localWorkflowGoal `json:"goals"`
}

type localWorkflowGoal struct {
	ID               string                      `json:"id"`
	Title            string                      `json:"title"`
	Status           string                      `json:"status"`
	Owner            string                      `json:"owner"`
	NextAction       string                      `json:"next_action"`
	IssueID          localWorkflowOptionalString `json:"issue_id,omitempty"`
	IssueBindingRef  localWorkflowOptionalString `json:"issue_binding_ref,omitempty"`
	SourceRef        string                      `json:"source_ref"`
	Reviewer         localWorkflowOptionalString `json:"reviewer,omitempty"`
	ArtifactRevision localWorkflowOptionalString `json:"artifact_revision,omitempty"`
	Criteria         []localWorkflowCriterion    `json:"criteria"`
	Attempts         []localWorkflowAttempt      `json:"attempts"`
	ReworkHistory    []localWorkflowRework       `json:"rework_history,omitempty"`
	Acceptance       *localWorkflowAcceptance    `json:"acceptance,omitempty"`
}

type localWorkflowView struct {
	SourceRevision string                  `json:"source_revision"`
	ObservedAt     string                  `json:"observed_at"`
	Goals          []localWorkflowGoalView `json:"goals"`
}

type localWorkflowGoalView struct {
	localWorkflowGoal
	IssueIdentifier string `json:"issue_identifier,omitempty"`
	IssueLinkState  string `json:"issue_link_state,omitempty"`
}

type localWorkflowCriterion struct {
	ID          string                      `json:"id"`
	Label       string                      `json:"label"`
	Status      string                      `json:"status"`
	EvidenceRef localWorkflowOptionalString `json:"evidence_ref,omitempty"`
}

type localWorkflowAttempt struct {
	ID           string                      `json:"id"`
	Harness      string                      `json:"harness"`
	Owner        string                      `json:"owner"`
	Status       string                      `json:"status"`
	SessionRef   localWorkflowOptionalString `json:"session_ref,omitempty"`
	ResultRef    localWorkflowOptionalString `json:"result_ref,omitempty"`
	ReturnRef    localWorkflowOptionalString `json:"return_ref,omitempty"`
	AdmissionRef localWorkflowOptionalString `json:"admission_ref,omitempty"`
	ReceiptRef   localWorkflowOptionalString `json:"receipt_ref,omitempty"`
}

type localWorkflowAcceptance struct {
	Owner       string `json:"owner"`
	Revision    string `json:"revision"`
	EvidenceRef string `json:"evidence_ref"`
}

type localWorkflowRework struct {
	Owner        string   `json:"owner"`
	Revision     string   `json:"revision"`
	EvidenceRef  string   `json:"evidence_ref"`
	CriterionIDs []string `json:"criterion_ids"`
}

type localWorkflowOptionalString string

func (s *localWorkflowOptionalString) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil || !localWorkflowLabel(value) {
		return errInvalidLocalWorkflow
	}
	*s = localWorkflowOptionalString(value)
	return nil
}

// ValidateLocalWorkflowConfig validates the startup declaration. The source
// itself can be replaced without restarting and is validated on access.
func ValidateLocalWorkflowConfig(path, workspaceID string) error {
	if path == "" && workspaceID == "" {
		return nil
	}
	if !filepath.IsAbs(path) {
		return errors.New("MULTICA_LOCAL_WORKFLOW_FILE must be an absolute ledger path when local workflow is enabled")
	}
	if _, ok := localWorkflowIssueID(workspaceID); !ok {
		return errors.New("MULTICA_LOCAL_WORKFLOW_WORKSPACE_ID must be a canonical nonzero workspace UUID when local workflow is enabled")
	}
	return nil
}

// GetLocalWorkflow reads the operator's ledger anew and projects its links
// using native issue visibility. The route supplies human and workspace gates.
func (h *Handler) GetLocalWorkflow(w http.ResponseWriter, r *http.Request) {
	if middleware.IsPersonalAccessToken(r.Context()) {
		writeError(w, http.StatusForbidden, humanActorOnlyMessage)
		return
	}
	ctx := r.Context()
	member, ok := ctxMember(ctx)
	if !ok || !member.UserID.Valid || uuidToString(member.WorkspaceID) != h.cfg.LocalWorkflowWorkspaceID {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	// Evaluate membership and every native link against one primary database
	// snapshot, including the hidden project set reused across the response.
	snapshot, tx, err := h.beginIssueTableSnapshot(ctx)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "local workflow links are unavailable")
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.Background())
		}
	}()
	member, err = snapshot.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
		UserID: member.UserID, WorkspaceID: member.WorkspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "local workflow links are unavailable")
		return
	}
	if projectaccess.IsGuestRole(member.Role) && !middleware.GuestMayRequest(r) {
		middleware.RefuseGuest(w, r)
		return
	}
	workflow, err := readLocalWorkflow(h.cfg.LocalWorkflowFile)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "local workflow source is unavailable")
		return
	}
	view, err := snapshot.localWorkflowView(ctx, member, workflow)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "local workflow links are unavailable")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "local workflow links are unavailable")
		return
	}
	committed = true
	writeJSON(w, http.StatusOK, view)
}

func (h *Handler) localWorkflowView(ctx context.Context, member db.Member, workflow localWorkflow) (localWorkflowView, error) {
	workspaceUUID := member.WorkspaceID
	view := localWorkflowView{SourceRevision: workflow.SourceRevision, ObservedAt: workflow.ObservedAt, Goals: make([]localWorkflowGoalView, 0, len(workflow.Goals))}
	prefix := sync.OnceValue(func() string { return h.getIssuePrefix(ctx, workspaceUUID) })
	hiddenProjects := sync.OnceValues(func() (projectaccess.Hidden, error) {
		return projectaccess.ForMember(ctx, h.Queries, member)
	})
	resolver := issuestatus.NewResolver(workspaceUUID)
	for _, goal := range workflow.Goals {
		entry := localWorkflowGoalView{localWorkflowGoal: goal}
		entry.IssueBindingRef = ""
		if goal.IssueID != "" {
			issueID, _ := localWorkflowIssueID(string(goal.IssueID))
			issue, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{WorkspaceID: workspaceUUID, ID: issueID})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return view, err
			}
			if errors.Is(err, pgx.ErrNoRows) {
				entry.IssueID, entry.IssueLinkState = "", "unavailable"
			} else if err := h.projectLocalWorkflowIssue(ctx, &entry, issue, resolver, prefix, hiddenProjects); err != nil {
				return view, err
			}
		}
		view.Goals = append(view.Goals, entry)
	}
	return view, nil
}

func (h *Handler) projectLocalWorkflowIssue(ctx context.Context, entry *localWorkflowGoalView, issue db.Issue, resolver *issuestatus.Resolver, prefix func() string, hiddenProjects func() (projectaccess.Hidden, error)) error {
	var archived bool
	if issue.ProjectID.Valid {
		project, err := h.Queries.GetProjectInWorkspace(ctx, db.GetProjectInWorkspaceParams{WorkspaceID: issue.WorkspaceID, ID: issue.ProjectID})
		if errors.Is(err, pgx.ErrNoRows) {
			entry.IssueID, entry.IssueLinkState = "", "unavailable"
			return nil
		}
		if err != nil {
			return err
		}
		archived = project.ArchivedAt.Valid
	}
	hidden, err := hiddenProjects()
	if err != nil {
		return err
	}
	if !hidden.CanSeeProject(issue.ProjectID) {
		entry.IssueID, entry.IssueLinkState = "", "unavailable"
		return nil
	}
	if issuePrefix := prefix(); issuePrefix != "" {
		entry.IssueIdentifier = issueIdentifier(issuePrefix, issue.Number)
	} else {
		return errInvalidLocalWorkflow
	}
	if archived {
		entry.IssueLinkState = "archived"
		return nil
	}
	category := resolver.Category(ctx, h.Queries, issue.Status)
	if entry.Status != "accepted" && terminalWorkflowCategory(category) {
		entry.IssueLinkState = "terminal_pending"
	}
	return resolver.Err()
}

type localWorkflowFinishHold struct {
	code    string
	message string
}

func (hold *localWorkflowFinishHold) Error() string { return hold.message }

type localWorkflowFinishGuard struct {
	loadPending func() (map[pgtype.UUID]struct{}, error)
}

// newLocalWorkflowFinishGuard takes one ledger snapshot per write request,
// lazily on the first terminal target.
func (h *Handler) newLocalWorkflowFinishGuard(workspaceID pgtype.UUID) *localWorkflowFinishGuard {
	path := h.cfg.LocalWorkflowFile
	if id := uuidToString(workspaceID); id == "" || id != h.cfg.LocalWorkflowWorkspaceID || strings.TrimSpace(path) == "" {
		return nil
	}
	loadPending := sync.OnceValues(func() (map[pgtype.UUID]struct{}, error) {
		workflow, err := readLocalWorkflow(path)
		if err != nil {
			return nil, err
		}
		pending := make(map[pgtype.UUID]struct{})
		for _, goal := range workflow.Goals {
			if goal.IssueID != "" && goal.Status != "accepted" {
				id, _ := localWorkflowIssueID(string(goal.IssueID))
				pending[id] = struct{}{}
			}
		}
		return pending, nil
	})
	return &localWorkflowFinishGuard{loadPending: loadPending}
}

func terminalWorkflowCategory(category string) bool {
	return category == issuestatus.CategoryDone || category == issuestatus.CategoryClosed
}

func (guard *localWorkflowFinishGuard) check(issueID pgtype.UUID, category string) *localWorkflowFinishHold {
	if guard == nil {
		return nil
	}
	switch category {
	case issuestatus.CategoryDone, issuestatus.CategoryClosed:
	case issuestatus.CategoryUnstarted, issuestatus.CategoryStarted:
		return nil
	default:
		return &localWorkflowFinishHold{"local_workflow_status_unavailable", "The destination status could not be verified. Refresh the issue statuses and retry."}
	}
	pending, err := guard.loadPending()
	if err != nil {
		return &localWorkflowFinishHold{"local_workflow_unavailable", "The local workflow ledger is unavailable. Restore it before moving an issue to Done or Closed."}
	}
	if _, blocked := pending[issueID]; blocked {
		return &localWorkflowFinishHold{"local_workflow_acceptance_required", "Complete the goal's review and record acceptance in the local workflow before moving this issue to Done or Closed."}
	}
	return nil
}

func (h *Handler) checkLocalWorkflowStatus(ctx context.Context, guard *localWorkflowFinishGuard, resolver *issuestatus.Resolver, issue db.Issue, target string) *localWorkflowFinishHold {
	if guard == nil || target == "" {
		return nil
	}
	if resolver == nil {
		resolver = issuestatus.NewResolver(issue.WorkspaceID)
	}
	return guard.check(issue.ID, resolver.Category(ctx, h.issueStatusCatalog(), target))
}

func readLocalWorkflow(path string) (localWorkflow, error) {
	var workflow localWorkflow
	if !filepath.IsAbs(path) {
		return workflow, errInvalidLocalWorkflow
	}
	// Trust requires both the ledger bytes and the directory entry that the
	// operator atomically replaces to be protected from group and other writes.
	parent, err := os.Stat(filepath.Dir(path))
	if err != nil || !parent.IsDir() || parent.Mode().Perm()&0o022 != 0 {
		return workflow, errInvalidLocalWorkflow
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || info.Size() > localWorkflowMaxBytes {
		return workflow, errInvalidLocalWorkflow
	}
	file, err := os.Open(path)
	if err != nil {
		return workflow, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || info.Size() > localWorkflowMaxBytes {
		return workflow, errInvalidLocalWorkflow
	}
	data, err := io.ReadAll(io.LimitReader(file, localWorkflowMaxBytes+1))
	if err != nil || len(data) > localWorkflowMaxBytes || !utf8.Valid(data) {
		return workflow, errInvalidLocalWorkflow
	}
	if filepath.Ext(path) == ".md" {
		data = localWorkflowMarkdownJSON(data)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&workflow); err != nil {
		return workflow, err
	}
	// Require exact lowercase JSON keys as encoding/json also accepts aliases
	// with different capitalization, including when both keys appear together.
	if err := checkJSONKeys(data, localWorkflowJSONKey, true); err != nil {
		return workflow, err
	}
	if !workflow.valid() {
		return workflow, errInvalidLocalWorkflow
	}
	return workflow, nil
}

func localWorkflowJSONKey(key string) bool {
	for _, char := range key {
		if char != '_' && (char < 'a' || char > 'z') {
			return false
		}
	}
	return true
}

// A .md ledger has exactly one unindented ```local-workflow opening line
// and a matching bare ``` closing line. LF and CRLF are supported. The
// projection ignores ledger content outside those markers.
func localWorkflowMarkdownJSON(data []byte) []byte {
	start := -1
	var record []byte
	for rest := data; len(rest) > 0; {
		lineStart := len(data) - len(rest)
		line, next, _ := bytes.Cut(rest, []byte("\n"))
		rest = next
		line = bytes.TrimSuffix(line, []byte("\r"))
		switch string(line) {
		case "```local-workflow":
			if start >= 0 || record != nil {
				return nil
			}
			start = len(data) - len(rest)
		case "```":
			if start >= 0 {
				record = data[start:lineStart]
				start = -1
			}
		}
	}
	return record
}

func (workflow localWorkflow) valid() bool {
	if !localWorkflowLabel(workflow.SourceRevision) || workflow.Goals == nil || !localWorkflowTimestamp.MatchString(workflow.ObservedAt) || strings.HasPrefix(workflow.ObservedAt, "0000") {
		return false
	}
	if _, err := time.Parse(time.RFC3339, workflow.ObservedAt); err != nil {
		return false
	}
	goalIDs := make(map[string]struct{}, len(workflow.Goals))
	issueIDs := make(map[localWorkflowOptionalString]struct{})
	sourceRefs := make(map[string]struct{}, len(workflow.Goals))
	receipts := make(map[localWorkflowOptionalString]struct{})
	for _, goal := range workflow.Goals {
		if !addLocalWorkflowID(goalIDs, goal.ID) || !addLocalWorkflowUnique(sourceRefs, goal.SourceRef) || !goal.valid(receipts) {
			return false
		}
		if goal.IssueID != "" && !addLocalWorkflowUnique(issueIDs, goal.IssueID) {
			return false
		}
	}
	return true
}

func (goal localWorkflowGoal) valid(receipts map[localWorkflowOptionalString]struct{}) bool {
	if !localWorkflowLabels(goal.Title, goal.Owner, goal.NextAction, goal.SourceRef) || len(goal.Criteria) == 0 || goal.Attempts == nil {
		return false
	}
	if goal.IssueID != "" {
		if _, ok := localWorkflowIssueID(string(goal.IssueID)); !ok {
			return false
		}
	} else if goal.IssueBindingRef != "" {
		return false
	}
	if string(goal.Reviewer) == goal.Owner {
		return false
	}
	switch goal.Status {
	case "queued", "working", "verifying", "rework", "blocked", "paused", "accepted":
	default:
		return false
	}
	accepted := goal.Status == "accepted"
	if (goal.Acceptance != nil) != accepted {
		return false
	}
	if accepted && !goal.validAcceptance() {
		return false
	}

	criterionIDs := make(map[string]struct{}, len(goal.Criteria))
	for _, criterion := range goal.Criteria {
		if !addLocalWorkflowID(criterionIDs, criterion.ID) || !localWorkflowLabel(criterion.Label) {
			return false
		}
		switch criterion.Status {
		case "pending", "evidenced", "accepted":
		default:
			return false
		}
		if (criterion.Status == "pending") != (criterion.EvidenceRef == "") {
			return false
		}
		if accepted != (criterion.Status == "accepted") {
			return false
		}
	}

	attemptIDs := make(map[string]struct{}, len(goal.Attempts))
	implementationOwners := map[string]struct{}{goal.Owner: {}}
	for _, attempt := range goal.Attempts {
		if !addLocalWorkflowID(attemptIDs, attempt.ID) || !localWorkflowLabels(attempt.Harness, attempt.Owner) ||
			attempt.SessionRef == "" || attempt.ReturnRef == "" || attempt.AdmissionRef == "" {
			return false
		}
		terminal := attempt.terminal()
		if (!terminal && attempt.Status != "running") || terminal != (attempt.ReceiptRef != "") {
			return false
		}
		implementationOwners[attempt.Owner] = struct{}{}
		if !addLocalWorkflowUnique(receipts, attempt.AdmissionRef) ||
			(attempt.ReceiptRef != "" && !addLocalWorkflowUnique(receipts, attempt.ReceiptRef)) {
			return false
		}
		// The owner resolves required work and detaches optional work before
		// recording acceptance. Any other attempt status could still be active.
		if accepted && (!terminal || attempt.Owner == string(goal.Reviewer)) {
			return false
		}
	}
	reworkRefs := make(map[string]struct{}, len(goal.ReworkHistory))
	for _, entry := range goal.ReworkHistory {
		if !localWorkflowLabels(entry.Owner, entry.Revision, entry.EvidenceRef) || !addLocalWorkflowUnique(reworkRefs, entry.EvidenceRef) || len(entry.CriterionIDs) == 0 {
			return false
		}
		if _, conflict := implementationOwners[entry.Owner]; conflict {
			return false
		}
		seenCriteria := make(map[string]struct{}, len(entry.CriterionIDs))
		for _, criterionID := range entry.CriterionIDs {
			if _, known := criterionIDs[criterionID]; !known || !addLocalWorkflowUnique(seenCriteria, criterionID) {
				return false
			}
		}
	}
	return true
}

func (goal localWorkflowGoal) validAcceptance() bool {
	acceptance := goal.Acceptance
	return localWorkflowLabels(acceptance.Owner, acceptance.Revision, acceptance.EvidenceRef) &&
		string(goal.Reviewer) == acceptance.Owner && string(goal.ArtifactRevision) == acceptance.Revision
}

func (attempt localWorkflowAttempt) terminal() bool {
	switch attempt.Status {
	case "completed", "failed", "cancelled", "detached":
		return true
	default:
		return false
	}
}

func addLocalWorkflowID(seen map[string]struct{}, id string) bool {
	if !localWorkflowLabel(id) || strings.ContainsFunc(id, unicode.IsSpace) {
		return false
	}
	return addLocalWorkflowUnique(seen, id)
}

func addLocalWorkflowUnique[T comparable](seen map[T]struct{}, value T) bool {
	if _, exists := seen[value]; exists {
		return false
	}
	seen[value] = struct{}{}
	return true
}

func localWorkflowLabels(values ...string) bool {
	for _, value := range values {
		if !localWorkflowLabel(value) {
			return false
		}
	}
	return true
}

func localWorkflowLabel(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && utf8.RuneCountInString(value) <= 2048 &&
		!strings.ContainsFunc(value, func(r rune) bool {
			// encoding/json decodes an unpaired surrogate as RuneError.
			return unicode.IsControl(r) || r == '\uFEFF' || r == utf8.RuneError
		})
}

func localWorkflowIssueID(value string) (pgtype.UUID, bool) {
	id, err := util.ParseUUID(value)
	return id, err == nil && id.Bytes != [16]byte{} && uuidToString(id) == value
}
