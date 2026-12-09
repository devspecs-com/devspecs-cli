package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/devspecs-com/devspecs-cli/internal/config"
	"github.com/devspecs-com/devspecs-cli/internal/idgen"
	"github.com/devspecs-com/devspecs-cli/internal/indexquery"
	"github.com/devspecs-com/devspecs-cli/internal/repo"
	"github.com/devspecs-com/devspecs-cli/internal/retrieval"
	"github.com/devspecs-com/devspecs-cli/internal/store"
	"github.com/devspecs-com/devspecs-cli/internal/version"
	"github.com/spf13/cobra"
)

const (
	defaultTaskWorkspaceDir = "devspecs/tasks"
	legacyTaskWorkspaceDir  = ".devspecs/tasks"
	taskManifestFilename    = "task.json"
	taskProfileCodeChange   = "code-change"
	taskProfileGreenfield   = "greenfield"

	// taskSliceSlugBudget caps a generated slice slug, including any
	// de-duplication suffix and the follow-up ordinal added to the slice ID.
	taskSliceSlugBudget = 64
	// Audit verdicts for out-of-scope paths, in ascending precedence order.
	taskAuditVerdictPackMiss   = "pack_miss"
	taskAuditVerdictNewSurface = "new_surface"
	taskAuditVerdictDrift      = "drift"

	// taskAuditGitMaxBytes bounds the HEAD-tracking git calls the audit makes.
	taskAuditGitMaxBytes = 1 << 20
)

var taskLifecycleStages = []string{
	"packed",
	"planned",
	"started",
	"implemented",
	"validated",
	"done",
	"blocked",
	"completed",
	"split",
	"superseded",
	"cancelled",
	"rolled_back",
}

var taskDecisions = []string{
	"promote",
	"improve",
	"rework",
	"rollback",
	"block",
	"blocked",
	"complete",
	"completed",
	"split",
	"supersede",
	"superseded",
	"cancel",
	"cancelled",
	"continue",
}

type taskStartOptions struct {
	ID            string
	Dir           string
	Repo          string
	Series        string
	Profile       string
	Slices        []string
	WorkspaceLink taskWorkspaceLink
	NoRefresh     bool
	AsJSON        bool
	Force         bool
	Index         bool
	Quick         bool
}

type taskArtifactAddOptions struct {
	Dir    string
	Slice  string
	After  string
	Reason string
	AsJSON bool
	Index  bool
}

type taskStatusOptions struct {
	Dir    string
	AsJSON bool
}

type taskSyncOptions struct {
	Dir     string
	AsJSON  bool
	Refresh bool
}

type taskTargetOptions struct {
	Dir    string
	Target string
	AsJSON bool
}

type taskTargetStateOptions struct {
	Dir      string
	Target   string
	Stage    string
	Decision string
	Index    bool
	AsJSON   bool
}

type taskAuditOptions struct {
	Dir     string
	Target  string
	GitDiff bool
	AsJSON  bool
}

type taskDecideOptions struct {
	Dir      string
	Target   string
	Stage    string
	Decision string
	Index    bool
	AsJSON   bool
}

type taskCheckpointOptions struct {
	Dir              string
	Slice            string
	Target           string
	Stage            string
	Decision         string
	Note             string
	NoteFile         string
	Description      string
	DescriptionFile  string
	Goal             string
	Resources        []string
	FilesRead        []string
	FilesEdited      []string
	TestsRead        []string
	TestsRun         []string
	RunLogs          []string
	MissedFiles      []string
	NoiseFiles       []string
	Tasks            []string
	Learnings        []string
	NextTarget       string
	NextDecision     string
	DurableRecord    string
	DurableArtifacts []string
	Supersedes       []string
	GitDiff          bool
	FromGit          bool
	GitDiffMax       int
	TestOutput       bool
	TestMax          int
	Index            bool
	Draft            bool
	AsJSON           bool
	gitEvidence      *taskGitDiffEvidence
	runLogEvidence   []taskCommandRunEvidence
}

type taskStartOutput struct {
	TaskID            string                 `json:"task_id"`
	Series            string                 `json:"series"`
	Profile           string                 `json:"profile"`
	Query             string                 `json:"query"`
	Workspace         string                 `json:"workspace"`
	IndexPath         string                 `json:"index_path"`
	FirstSlicePath    string                 `json:"first_slice_path"`
	ResultPath        string                 `json:"result_path"`
	Slices            []taskStartSliceOutput `json:"slices,omitempty"`
	ManifestPath      string                 `json:"manifest_path"`
	IndexedPaths      []string               `json:"indexed_paths,omitempty"`
	PrimaryFiles      []string               `json:"primary_files,omitempty"`
	TestFiles         []string               `json:"test_files,omitempty"`
	DocsConfigFiles   []string               `json:"docs_config_files,omitempty"`
	NoiseRiskFiles    []string               `json:"noise_risk_files,omitempty"`
	AdvisoryFiles     []taskAdvisoryFile     `json:"advisory_files,omitempty"`
	FreshnessWarnings []taskFreshnessWarning `json:"freshness_warnings,omitempty"`
	RiskCards         []taskRiskCard         `json:"risk_cards,omitempty"`
	PackCompleteness  string                 `json:"pack_completeness"`
}

type taskStartSliceOutput struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	PlanPath   string `json:"plan_path"`
	ResultPath string `json:"result_path"`
}

type taskArtifactAddOutput struct {
	TaskID       string               `json:"task_id"`
	Series       string               `json:"series"`
	Slice        taskStartSliceOutput `json:"slice"`
	ManifestPath string               `json:"manifest_path"`
	IndexPath    string               `json:"index_path"`
	IndexedPaths []string             `json:"indexed_paths,omitempty"`
}

type taskStatusOutput struct {
	TaskID               string                  `json:"task_id"`
	Series               string                  `json:"series"`
	Profile              string                  `json:"profile,omitempty"`
	WorkspaceID          string                  `json:"workspace_id,omitempty"`
	WorkspaceRoot        string                  `json:"workspace_root,omitempty"`
	ParentChange         string                  `json:"parent_change,omitempty"`
	RepoAlias            string                  `json:"repo_alias,omitempty"`
	Status               string                  `json:"status"`
	Decision             string                  `json:"decision,omitempty"`
	UpdatedAt            string                  `json:"updated_at,omitempty"`
	NextTarget           string                  `json:"next_target,omitempty"`
	NextTitle            string                  `json:"next_title,omitempty"`
	NextKind             string                  `json:"next_kind,omitempty"`
	NextCommand          string                  `json:"next_command,omitempty"`
	ThreadStatusCommand  string                  `json:"thread_status_command,omitempty"`
	ThreadApplyCommands  []string                `json:"thread_apply_commands,omitempty"`
	LatestCheckpointID   string                  `json:"latest_checkpoint_id,omitempty"`
	LatestCheckpoint     string                  `json:"latest_checkpoint,omitempty"`
	LatestCheckpointJSON string                  `json:"latest_checkpoint_json,omitempty"`
	Slices               []taskStatusSliceOutput `json:"slices,omitempty"`
	ArtifactFreshness    []taskArtifactFreshness `json:"artifact_freshness,omitempty"`
	Durability           *taskDurabilityReview   `json:"durability,omitempty"`
	LifecycleDiagnostics []string                `json:"lifecycle_diagnostics,omitempty"`
	LifecycleConflicts   []taskLifecycleConflict `json:"lifecycle_conflicts,omitempty"`
}

type taskStatusSliceOutput struct {
	ID                   string `json:"id"`
	Title                string `json:"title"`
	Kind                 string `json:"kind,omitempty"`
	ParentID             string `json:"parent_id,omitempty"`
	Reason               string `json:"reason,omitempty"`
	Stage                string `json:"stage,omitempty"`
	Decision             string `json:"decision,omitempty"`
	UpdatedAt            string `json:"updated_at,omitempty"`
	LatestCheckpointID   string `json:"latest_checkpoint_id,omitempty"`
	LatestCheckpoint     string `json:"latest_checkpoint,omitempty"`
	LatestCheckpointJSON string `json:"latest_checkpoint_json,omitempty"`
	Plan                 string `json:"plan"`
	Result               string `json:"result"`
}

type taskDecideOutput struct {
	TaskID       string   `json:"task_id"`
	Series       string   `json:"series"`
	Target       string   `json:"target"`
	Stage        string   `json:"stage,omitempty"`
	Decision     string   `json:"decision"`
	ManifestPath string   `json:"manifest_path"`
	IndexPath    string   `json:"index_path"`
	IndexedPaths []string `json:"indexed_paths,omitempty"`
}

type taskCheckpointOutput struct {
	TaskID             string   `json:"task_id"`
	Series             string   `json:"series,omitempty"`
	Slice              string   `json:"slice,omitempty"`
	CheckpointID       string   `json:"checkpoint_id,omitempty"`
	Stage              string   `json:"stage"`
	Decision           string   `json:"decision,omitempty"`
	CheckpointPath     string   `json:"checkpoint_path"`
	CheckpointJSONPath string   `json:"checkpoint_json_path"`
	ResultPath         string   `json:"result_path"`
	IndexedPaths       []string `json:"indexed_paths,omitempty"`
	GitDiffFiles       []string `json:"git_diff_files,omitempty"`
	LearningCount      int      `json:"learning_count,omitempty"`
	FactIndexed        bool     `json:"fact_indexed,omitempty"`
	TestEvidenceCount  int      `json:"test_evidence_count,omitempty"`
	DurableRecord      string   `json:"durable_record,omitempty"`
	DurableArtifacts   []string `json:"durable_artifacts,omitempty"`
	ThreadProjection   string   `json:"thread_projection,omitempty"`
	ThreadWarning      string   `json:"thread_warning,omitempty"`
}

type taskCheckpointDraftOutput struct {
	TaskID               string               `json:"task_id"`
	Series               string               `json:"series,omitempty"`
	Slice                string               `json:"slice,omitempty"`
	Stage                string               `json:"stage"`
	Decision             string               `json:"decision,omitempty"`
	Draft                bool                 `json:"draft"`
	Mutates              bool                 `json:"mutates"`
	CheckpointID         string               `json:"checkpoint_id"`
	CheckpointPathHint   string               `json:"checkpoint_path_hint"`
	CheckpointJSONHint   string               `json:"checkpoint_json_path_hint"`
	ResultPath           string               `json:"result_path"`
	CheckpointMarkdown   string               `json:"checkpoint_markdown"`
	CheckpointRecord     taskCheckpointRecord `json:"checkpoint_record"`
	ResultAppendMarkdown string               `json:"result_append_markdown"`
	GitDiffFiles         []string             `json:"git_diff_files,omitempty"`
	LearningCount        int                  `json:"learning_count,omitempty"`
	TestEvidenceCount    int                  `json:"test_evidence_count,omitempty"`
}

type taskSyncOutput struct {
	TaskID             string                  `json:"task_id"`
	Series             string                  `json:"series"`
	Profile            string                  `json:"profile,omitempty"`
	Workspace          string                  `json:"workspace"`
	ManifestPath       string                  `json:"manifest_path"`
	IndexedPaths       []string                `json:"indexed_paths,omitempty"`
	RefreshedArtifacts []taskArtifactRefresh   `json:"refreshed_artifacts,omitempty"`
	ArtifactFreshness  []taskArtifactFreshness `json:"artifact_freshness,omitempty"`
}

type taskArtifactFreshness struct {
	Path                 string `json:"path"`
	Kind                 string `json:"kind,omitempty"`
	ModifiedAt           string `json:"modified_at"`
	StateUpdatedAt       string `json:"state_updated_at"`
	LastTaskStateAt      string `json:"last_task_state_at,omitempty"`
	TaskJSONState        string `json:"task_json_state,omitempty"`
	ArtifactCaptureState string `json:"artifact_capture_state,omitempty"`
	NextCommand          string `json:"next_command,omitempty"`
	Reason               string `json:"reason"`
}

type taskArtifactRefresh struct {
	Path                   string `json:"path"`
	Kind                   string `json:"kind,omitempty"`
	ModifiedAt             string `json:"modified_at"`
	PreviousStateUpdatedAt string `json:"previous_state_updated_at,omitempty"`
	RefreshedAt            string `json:"refreshed_at"`
	Reason                 string `json:"reason"`
}

type taskTargetOutput struct {
	TaskID            string                  `json:"task_id"`
	Series            string                  `json:"series"`
	Profile           string                  `json:"profile,omitempty"`
	WorkspaceID       string                  `json:"workspace_id,omitempty"`
	WorkspaceRoot     string                  `json:"workspace_root,omitempty"`
	ParentChange      string                  `json:"parent_change,omitempty"`
	RepoAlias         string                  `json:"repo_alias,omitempty"`
	Query             string                  `json:"query"`
	Workspace         string                  `json:"workspace"`
	IndexPath         string                  `json:"index_path"`
	Target            string                  `json:"target"`
	Title             string                  `json:"title"`
	Kind              string                  `json:"kind,omitempty"`
	ParentID          string                  `json:"parent_id,omitempty"`
	Reason            string                  `json:"reason,omitempty"`
	Stage             string                  `json:"stage,omitempty"`
	Decision          string                  `json:"decision,omitempty"`
	PlanPath          string                  `json:"plan_path"`
	ResultPath        string                  `json:"result_path"`
	SiblingTargets    []string                `json:"sibling_targets,omitempty"`
	ArtifactFreshness []taskArtifactFreshness `json:"artifact_freshness,omitempty"`
	PlanBody          string                  `json:"plan_body,omitempty"`
}

type taskPromptOutput struct {
	TaskID             string             `json:"task_id"`
	Target             string             `json:"target"`
	Prompt             string             `json:"prompt"`
	TargetContext      taskTargetOutput   `json:"target_context"`
	SiblingTargets     []string           `json:"sibling_targets,omitempty"`
	PriorSliceEvidence []taskAdvisoryFile `json:"prior_slice_evidence,omitempty"`
}

type taskAuditOutput struct {
	TaskID          string   `json:"task_id"`
	Series          string   `json:"series"`
	Target          string   `json:"target"`
	Title           string   `json:"title"`
	Recommendation  string   `json:"recommendation"`
	ObservedEdited  []string `json:"observed_edited,omitempty"`
	GitDiffFiles    []string `json:"git_diff_files,omitempty"`
	InScopePaths    []string `json:"in_scope_paths,omitempty"`
	ReviewPaths     []string `json:"review_paths,omitempty"`
	OutOfScopePaths []string `json:"out_of_scope_paths,omitempty"`
	PackMissPaths   []string `json:"pack_miss_paths,omitempty"`
	NewSurfacePaths []string `json:"new_surface_paths,omitempty"`
	DriftPaths      []string `json:"drift_paths,omitempty"`
	Unclassified    []string `json:"unclassified_paths,omitempty"`
	AllowedSurface  []string `json:"allowed_surface,omitempty"`
	ReviewSurface   []string `json:"review_surface,omitempty"`
	Checkpoints     []string `json:"checkpoints,omitempty"`
	Notes           []string `json:"notes,omitempty"`
}

type taskManifest struct {
	TaskID               string                  `json:"task_id"`
	Series               string                  `json:"series,omitempty"`
	Profile              string                  `json:"profile,omitempty"`
	WorkspaceID          string                  `json:"workspace_id,omitempty"`
	WorkspaceRoot        string                  `json:"workspace_root,omitempty"`
	ParentChange         string                  `json:"parent_change,omitempty"`
	RepoAlias            string                  `json:"repo_alias,omitempty"`
	Query                string                  `json:"query"`
	Status               string                  `json:"status"`
	Decision             string                  `json:"decision,omitempty"`
	CreatedAt            string                  `json:"created_at"`
	UpdatedAt            string                  `json:"updated_at,omitempty"`
	LatestCheckpointID   string                  `json:"latest_checkpoint_id,omitempty"`
	LatestCheckpoint     string                  `json:"latest_checkpoint,omitempty"`
	LatestCheckpointJSON string                  `json:"latest_checkpoint_json,omitempty"`
	RepoRoot             string                  `json:"repo_root"`
	Workspace            string                  `json:"workspace"`
	Artifacts            taskArtifactPaths       `json:"artifacts"`
	Predicted            taskPredictedContext    `json:"predicted_context"`
	AdvisoryFiles        []taskAdvisoryFile      `json:"advisory_files,omitempty"`
	FreshnessWarnings    []taskFreshnessWarning  `json:"freshness_warnings,omitempty"`
	RiskCards            []taskRiskCard          `json:"risk_cards,omitempty"`
	Confidence           taskConfidence          `json:"confidence"`
	Durability           taskDurabilityReview    `json:"durability,omitempty"`
	LifecycleDiagnostics []string                `json:"-"`
	LifecycleConflicts   []taskLifecycleConflict `json:"-"`
}

type taskDurabilityReview struct {
	Required       bool     `json:"required,omitempty"`
	Disposition    string   `json:"disposition,omitempty"`
	Artifacts      []string `json:"artifacts,omitempty"`
	DeferredTarget string   `json:"deferred_target,omitempty"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
}

type taskWorkspaceLink struct {
	WorkspaceID   string `json:"workspace_id,omitempty"`
	WorkspaceRoot string `json:"workspace_root,omitempty"`
	ParentChange  string `json:"parent_change,omitempty"`
	RepoAlias     string `json:"repo_alias,omitempty"`
}

func taskWorkspaceLinkFromManifest(manifest taskManifest) taskWorkspaceLink {
	return taskWorkspaceLink{
		WorkspaceID:   strings.TrimSpace(manifest.WorkspaceID),
		WorkspaceRoot: strings.TrimSpace(manifest.WorkspaceRoot),
		ParentChange:  strings.TrimSpace(manifest.ParentChange),
		RepoAlias:     strings.TrimSpace(manifest.RepoAlias),
	}
}

func hasTaskWorkspaceLink(link taskWorkspaceLink) bool {
	return strings.TrimSpace(link.WorkspaceID) != "" ||
		strings.TrimSpace(link.WorkspaceRoot) != "" ||
		strings.TrimSpace(link.ParentChange) != "" ||
		strings.TrimSpace(link.RepoAlias) != ""
}

type taskArtifactPaths struct {
	Series     string              `json:"series,omitempty"`
	Index      string              `json:"index"`
	FirstSlice string              `json:"first_slice,omitempty"`
	Result     string              `json:"result,omitempty"`
	Slices     []taskSliceArtifact `json:"slices,omitempty"`
}

type taskSliceArtifact struct {
	ID                   string `json:"id"`
	Title                string `json:"title"`
	Plan                 string `json:"plan"`
	Result               string `json:"result"`
	Kind                 string `json:"kind,omitempty"`
	ParentID             string `json:"parent_id,omitempty"`
	Reason               string `json:"reason,omitempty"`
	Stage                string `json:"stage,omitempty"`
	Decision             string `json:"decision,omitempty"`
	UpdatedAt            string `json:"updated_at,omitempty"`
	LatestCheckpointID   string `json:"latest_checkpoint_id,omitempty"`
	LatestCheckpoint     string `json:"latest_checkpoint,omitempty"`
	LatestCheckpointJSON string `json:"latest_checkpoint_json,omitempty"`
}

type taskPredictedContext struct {
	RelevantAreas       []string            `json:"relevant_areas,omitempty"`
	PrimaryFiles        []taskPredictedFile `json:"primary_files,omitempty"`
	Tests               []taskPredictedFile `json:"tests,omitempty"`
	DocsPlansConfig     []taskPredictedFile `json:"docs_plans_config,omitempty"`
	SupportingContext   []taskPredictedFile `json:"supporting_context,omitempty"`
	NoiseRisks          []taskPredictedFile `json:"noise_risks,omitempty"`
	RelatedGitReceipts  []taskGitReceipt    `json:"related_git_receipts,omitempty"`
	ReceiptMissingFiles []string            `json:"receipt_missing_files,omitempty"`
}

type taskPredictedFile struct {
	Path     string   `json:"path"`
	Title    string   `json:"title,omitempty"`
	Kind     string   `json:"kind,omitempty"`
	Subtype  string   `json:"subtype,omitempty"`
	Role     string   `json:"role,omitempty"`
	Evidence []string `json:"evidence,omitempty"`
}

type taskGitReceipt struct {
	SHA          string   `json:"sha"`
	ShortSHA     string   `json:"short_sha,omitempty"`
	CommittedAt  string   `json:"committed_at,omitempty"`
	Subject      string   `json:"subject"`
	MatchedPaths []string `json:"matched_paths,omitempty"`
	RelatedPaths []string `json:"related_paths,omitempty"`
	MatchedTerms []string `json:"matched_terms,omitempty"`
	Signals      []string `json:"signals,omitempty"`
}

type taskFreshnessWarning struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type taskAdvisoryFile struct {
	Path       string   `json:"path"`
	Kind       string   `json:"kind"`
	Source     string   `json:"source"`
	Evidence   []string `json:"evidence,omitempty"`
	AgentCheck string   `json:"agent_check,omitempty"`
}

type taskRiskCard struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Severity   string   `json:"severity"`
	Source     string   `json:"source"`
	Evidence   []string `json:"evidence,omitempty"`
	AgentCheck string   `json:"agent_check"`
	Count      int      `json:"count,omitempty"`
}

type taskConfidence struct {
	PrimaryFileConfidence  string   `json:"primary_file_confidence"`
	TestCoverageConfidence string   `json:"test_coverage_confidence"`
	DocsConfigConfidence   string   `json:"docs_config_confidence"`
	GitReceiptConfidence   string   `json:"git_receipt_confidence"`
	NoiseRisk              string   `json:"noise_risk"`
	PackCompleteness       string   `json:"pack_completeness"`
	Why                    []string `json:"why,omitempty"`
	AgentInstruction       string   `json:"agent_instruction"`
}

type taskCheckpointRecord struct {
	SchemaVersion            int                              `json:"schema_version"`
	EventKind                string                           `json:"event_kind,omitempty"`
	CheckpointID             string                           `json:"checkpoint_id,omitempty"`
	SupersedesCheckpointIDs  []string                         `json:"supersedes_checkpoint_ids,omitempty"`
	TaskID                   string                           `json:"task_id"`
	WorkspaceID              string                           `json:"workspace_id,omitempty"`
	WorkspaceRoot            string                           `json:"workspace_root,omitempty"`
	ParentChange             string                           `json:"parent_change,omitempty"`
	RepoAlias                string                           `json:"repo_alias,omitempty"`
	Target                   string                           `json:"target,omitempty"`
	Series                   string                           `json:"series,omitempty"`
	Query                    string                           `json:"query,omitempty"`
	Slice                    string                           `json:"slice,omitempty"`
	SliceTitle               string                           `json:"slice_title,omitempty"`
	ParentSlice              string                           `json:"parent_slice,omitempty"`
	Iteration                string                           `json:"iteration,omitempty"`
	Stage                    string                           `json:"stage"`
	Decision                 string                           `json:"decision,omitempty"`
	CreatedAt                string                           `json:"created_at"`
	Goal                     string                           `json:"goal,omitempty"`
	Description              string                           `json:"description,omitempty"`
	Note                     string                           `json:"note,omitempty"`
	Resources                []string                         `json:"resources,omitempty"`
	FilesRead                []string                         `json:"files_read,omitempty"`
	FilesEdited              []string                         `json:"files_edited,omitempty"`
	TestsRead                []string                         `json:"tests_read,omitempty"`
	TestsRun                 []string                         `json:"tests_run,omitempty"`
	MissedFiles              []string                         `json:"missed_files,omitempty"`
	NoiseFiles               []string                         `json:"noise_files,omitempty"`
	Tasks                    []string                         `json:"tasks,omitempty"`
	ActualContext            taskCheckpointActualContext      `json:"actual_context,omitempty"`
	PredictedContextFeedback taskPredictedContextFeedback     `json:"predicted_context_feedback,omitempty"`
	Evidence                 taskCheckpointEvidence           `json:"evidence,omitempty"`
	Learnings                []taskCheckpointLearning         `json:"learnings,omitempty"`
	Next                     taskCheckpointNextRecommendation `json:"next,omitempty"`
	DurableRecord            string                           `json:"durable_record,omitempty"`
	DurableArtifacts         []string                         `json:"durable_artifacts,omitempty"`
}

type taskCheckpointActualContext struct {
	FilesRead   []string `json:"files_read,omitempty"`
	FilesEdited []string `json:"files_edited,omitempty"`
	TestsRead   []string `json:"tests_read,omitempty"`
	TestsRun    []string `json:"tests_run,omitempty"`
}

type taskPredictedContextFeedback struct {
	RelevantFound       []string `json:"relevant_found,omitempty"`
	CriticalMissed      []string `json:"critical_missed,omitempty"`
	DistractingIncluded []string `json:"distracting_included,omitempty"`
}

type taskCheckpointLearning struct {
	LearningType string   `json:"learning_type"`
	Summary      string   `json:"summary"`
	EvidenceRefs []string `json:"evidence_refs,omitempty"`
	AppliesTo    string   `json:"applies_to,omitempty"`
	Confidence   string   `json:"confidence,omitempty"`
}

type taskCheckpointNextRecommendation struct {
	RecommendedTarget   string `json:"recommended_target,omitempty"`
	RecommendedDecision string `json:"recommended_decision,omitempty"`
}

type taskCheckpointEvidence struct {
	GitDiff      *taskGitDiffEvidence     `json:"git_diff,omitempty"`
	TestCommands []taskCommandRunEvidence `json:"test_commands,omitempty"`
	GitDiffPaths []string                 `json:"git_diff_paths,omitempty"`
	PlanRefs     []string                 `json:"plan_refs,omitempty"`
}

type taskGitDiffEvidence struct {
	Command      string   `json:"command"`
	Status       string   `json:"status,omitempty"`
	Stat         string   `json:"stat,omitempty"`
	ChangedFiles []string `json:"changed_files,omitempty"`
	MaxBytes     int      `json:"max_bytes"`
	Truncated    bool     `json:"truncated"`
	Error        string   `json:"error,omitempty"`
}

type taskCommandRunEvidence struct {
	Command   string `json:"command"`
	Source    string `json:"source,omitempty"`
	ExitCode  int    `json:"exit_code"`
	Output    string `json:"output,omitempty"`
	MaxBytes  int    `json:"max_bytes"`
	Truncated bool   `json:"truncated"`
	TimedOut  bool   `json:"timed_out,omitempty"`
	Error     string `json:"error,omitempty"`
}

// NewTaskCmd creates the ds task command group.
func NewTaskCmd() *cobra.Command {
	var opts taskStartOptions
	opts.Dir = defaultTaskWorkspaceDir
	opts.Profile = taskProfileCodeChange
	opts.Index = true

	cmd := &cobra.Command{
		Use:   "task <query>",
		Short: "Create a bounded task workspace with packed context",
		Long: `Create a local task workspace from a repo-grounded query.

The workspace is intentionally uncertainty-aware: it separates evidence from
inference, creates named task-slice plan/result artifacts, and leaves checkpoint
templates for recording actual reads, edits, tests, misses, and noise.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskStart(cmd, args[0], opts)
		},
	}

	addRepoTargetPersistentFlag(cmd)
	cmd.Flags().StringVar(&opts.ID, "id", "", "Task ID to use instead of a generated slug")
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().StringVar(&opts.Series, "series", "", "Series prefix for generated artifacts, e.g. A or B; defaults to the next available alphabetic series")
	cmd.Flags().StringVar(&opts.Profile, "profile", taskProfileCodeChange, "Task generation profile: code-change or greenfield")
	cmd.Flags().StringArrayVar(&opts.Slices, "slice", nil, "Task slice title to scaffold; may be repeated")
	cmd.Flags().BoolVar(&opts.NoRefresh, "no-refresh", false, "Skip auto-scan freshness check")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	cmd.Flags().BoolVar(&opts.Force, "force", false, "Overwrite an existing task workspace")
	cmd.Flags().BoolVar(&opts.Index, "index", true, "Capture the series index and slice plans into the DevSpecs index")
	cmd.Flags().BoolVar(&opts.Quick, "quick", false, "Create a compact one-off task workspace")

	cmd.AddCommand(newTaskQuickCmd())
	cmd.AddCommand(newTaskSliceCmd())
	cmd.AddCommand(newTaskIterationCmd())
	cmd.AddCommand(newTaskSyncCmd())
	cmd.AddCommand(newTaskRefreshCmd())
	cmd.AddCommand(newTaskNextCmd())
	cmd.AddCommand(newTaskShowCmd())
	cmd.AddCommand(newTaskPromptCmd())
	cmd.AddCommand(newTaskStartTargetCmd())
	cmd.AddCommand(newTaskFinishCmd())
	cmd.AddCommand(newTaskAuditCmd())
	cmd.AddCommand(newTaskStatusCmd())
	cmd.AddCommand(newTaskDecideCmd())
	cmd.AddCommand(newTaskCheckpointCmd())
	cmd.AddCommand(newTaskEvaluateCmd())
	return cmd
}

func newTaskQuickCmd() *cobra.Command {
	var opts taskStartOptions
	opts.Dir = defaultTaskWorkspaceDir
	opts.Profile = taskProfileCodeChange
	opts.Index = true
	opts.Quick = true
	cmd := &cobra.Command{
		Use:    "quick <query>",
		Short:  "Compatibility alias for ds task --quick",
		Hidden: true,
		Long: "Create a one-off task workspace for a small change.\n\n" +
			"This uses the normal task manifest, source/test pack, risk cards, and lifecycle\n" +
			"commands, but prints a shorter handoff so tiny fixes do not start with a full\n" +
			"multi-slice ceremony. Prefer `ds task \"<goal>\" --quick` in new docs and scripts.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskStart(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.ID, "id", "", "Task ID to use instead of a generated slug")
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().StringVar(&opts.Series, "series", "", "Series prefix for generated artifacts, e.g. A or B; defaults to the next available alphabetic series")
	cmd.Flags().StringVar(&opts.Profile, "profile", taskProfileCodeChange, "Task generation profile: code-change or greenfield")
	cmd.Flags().BoolVar(&opts.NoRefresh, "no-refresh", false, "Skip auto-scan freshness check")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	cmd.Flags().BoolVar(&opts.Force, "force", false, "Overwrite an existing task workspace")
	cmd.Flags().BoolVar(&opts.Index, "index", true, "Capture the series index and slice plan into the DevSpecs index")
	return cmd
}

func newTaskSliceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "slice",
		Short: "Manage task slice artifacts",
	}
	cmd.AddCommand(newTaskSliceAddCmd())
	return cmd
}

func newTaskSliceAddCmd() *cobra.Command {
	var opts taskArtifactAddOptions
	opts.Dir = defaultTaskWorkspaceDir
	opts.Index = true
	cmd := &cobra.Command{
		Use:   "add <task-id> <title>",
		Short: "Add a slice or follow-up slice plan/result pair to a task workspace",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskSliceAdd(cmd, args[0], args[1], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().StringVar(&opts.After, "after", "", "Parent slice ID/title/plan/result when adding an improve/rework follow-up such as A01-1")
	cmd.Flags().StringVar(&opts.Reason, "reason", "", "Follow-up reason when --after is set, usually improve or rework")
	cmd.Flags().BoolVar(&opts.Index, "index", true, "Capture the updated index and new slice plan into the DevSpecs index")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func newTaskIterationCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "iteration",
		Short:  "Compatibility alias for ds task slice add --after",
		Hidden: true,
	}
	cmd.AddCommand(newTaskIterationAddCmd())
	return cmd
}

func newTaskIterationAddCmd() *cobra.Command {
	var opts taskArtifactAddOptions
	opts.Dir = defaultTaskWorkspaceDir
	opts.Reason = "improve"
	opts.Index = true
	cmd := &cobra.Command{
		Use:    "add <task-id> <title>",
		Short:  "Compatibility alias for ds task slice add --after",
		Hidden: true,
		Long:   "Add a follow-up slice under an existing slice.\n\nThis command remains for compatibility. Prefer `ds task slice add <task-id> \"<title>\" --after A01 --reason improve` in new docs and scripts.",
		Args:   cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskIterationAdd(cmd, args[0], args[1], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().StringVar(&opts.Slice, "slice", "", "Parent slice ID/title/plan/result; defaults to the first slice")
	cmd.Flags().StringVar(&opts.Reason, "reason", opts.Reason, "Follow-up reason, usually improve or rework")
	cmd.Flags().BoolVar(&opts.Index, "index", true, "Capture the updated index and new follow-up slice plan into the DevSpecs index")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func newTaskSyncCmd() *cobra.Command {
	var opts taskSyncOptions
	opts.Dir = defaultTaskWorkspaceDir
	cmd := &cobra.Command{
		Use:    "sync <task-id>",
		Short:  "Compatibility alias for ds task refresh",
		Long:   "Compatibility alias for ds task refresh.\n\nPrefer `ds task refresh <task-id>` for updating task artifacts in the local DevSpecs index without rewriting task docs.",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskSync(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func newTaskRefreshCmd() *cobra.Command {
	var opts taskSyncOptions
	opts.Dir = defaultTaskWorkspaceDir
	opts.Refresh = true
	cmd := &cobra.Command{
		Use:   "refresh <task-id>",
		Short: "Refresh task artifacts in the DevSpecs index without rewriting task docs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskSync(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func newTaskNextCmd() *cobra.Command {
	var opts taskTargetOptions
	opts.Dir = defaultTaskWorkspaceDir
	cmd := &cobra.Command{
		Use:    "next <task-id>",
		Short:  "Compatibility path for one unambiguous next target",
		Long:   "Hidden compatibility path. Prefer `ds apply <task-id>` to emit a bounded prompt or `ds thread task:<task-id>` to inspect named lanes. This command never chooses among multiple runnable threads.",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskNext(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func newTaskShowCmd() *cobra.Command {
	var opts taskTargetOptions
	opts.Dir = defaultTaskWorkspaceDir
	cmd := &cobra.Command{
		Use:   "show <task-id|target>",
		Short: "Show exact context for one task target",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskShow(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().StringVar(&opts.Target, "target", "", "Slice or follow-up target; defaults to the next target")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func newTaskPromptCmd() *cobra.Command {
	var opts taskTargetOptions
	opts.Dir = defaultTaskWorkspaceDir
	cmd := &cobra.Command{
		Use:    "prompt <task-id|target>",
		Short:  "Compatibility alias for ds apply",
		Long:   "Compatibility alias for ds apply.\n\nPrefer `ds apply <task-id>` or `ds apply <task-id> --target <target>` for the bounded one-slice agent prompt.",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskPrompt(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().StringVar(&opts.Target, "target", "", "Slice or follow-up target; defaults to the next target")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func newTaskStartTargetCmd() *cobra.Command {
	var opts taskTargetStateOptions
	opts.Dir = defaultTaskWorkspaceDir
	opts.Index = true
	cmd := &cobra.Command{
		Use:    "start <task-id|target>",
		Short:  "Compatibility alias for recording started state",
		Long:   "Compatibility alias for recording started state.\n\nPrefer `ds task checkpoint <task-id> --target <target> --stage started --decision continue` when you need a durable started receipt.",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskStartTarget(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().StringVar(&opts.Target, "target", "", "Slice or follow-up target; defaults to the next target")
	cmd.Flags().BoolVar(&opts.Index, "index", true, "Capture the updated task index into the DevSpecs index")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func newTaskFinishCmd() *cobra.Command {
	var opts taskTargetStateOptions
	opts.Dir = defaultTaskWorkspaceDir
	opts.Index = true
	cmd := &cobra.Command{
		Use:    "finish <task-id|target>",
		Short:  "Compatibility alias for ds task checkpoint",
		Long:   "Compatibility alias for ds task checkpoint.\n\nPrefer `ds task checkpoint <task-id> --target <target> --stage validated --decision <gate>` so the decision carries evidence and run receipts.",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskFinish(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().StringVar(&opts.Target, "target", "", "Slice or follow-up target; defaults to the started or next target")
	cmd.Flags().StringVar(&opts.Stage, "stage", "", "Lifecycle stage to set; inferred from decision when omitted")
	cmd.Flags().StringVar(&opts.Decision, "decision", "", "Decision gate: promote, improve, rework, rollback, block, complete, split, supersede, cancel, continue")
	cmd.Flags().BoolVar(&opts.Index, "index", true, "Capture the updated task index into the DevSpecs index")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func newTaskAuditCmd() *cobra.Command {
	var opts taskAuditOptions
	opts.Dir = defaultTaskWorkspaceDir
	cmd := &cobra.Command{
		Use:   "audit <task-id|target>",
		Short: "Audit whether observed edits stayed inside one task target",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskAudit(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().StringVar(&opts.Target, "target", "", "Slice or follow-up target; defaults to the next target")
	cmd.Flags().BoolVar(&opts.GitDiff, "git-diff", false, "Include current git diff changed files in the audit")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func newTaskStatusCmd() *cobra.Command {
	var opts taskStatusOptions
	opts.Dir = defaultTaskWorkspaceDir
	cmd := &cobra.Command{
		Use:   "status <task-id>",
		Short: "Show task series, slice, and follow-up state",
		Long: `Show lifecycle state for an existing DevSpecs task.

Use ds task status to inspect task, slice, follow-up, checkpoint, and decision
state. It does not discover new source or docs; use ds find for focused evidence
packs. It does not follow workspace graph links; use ds workspace trace when you
already know a workspace change or repo task ID.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskStatus(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func newTaskDecideCmd() *cobra.Command {
	var opts taskDecideOptions
	opts.Dir = defaultTaskWorkspaceDir
	opts.Index = true
	cmd := &cobra.Command{
		Use:    "decide <task-id|target>",
		Short:  "Compatibility shortcut for decision-only lifecycle updates",
		Long:   "Compatibility shortcut for decision-only lifecycle updates.\n\nPrefer `ds task checkpoint <task-id> --target <target> --decision <gate>` so the gate records what changed, what ran, and what remains.",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskDecide(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().StringVar(&opts.Target, "target", "", "Series or slice target ID/title/plan/result")
	cmd.Flags().StringVar(&opts.Stage, "stage", "", "Lifecycle stage to set; inferred from terminal decisions when omitted")
	cmd.Flags().StringVar(&opts.Decision, "decision", "", "Decision gate: promote, improve, rework, rollback, block, complete, split, supersede, cancel, continue")
	cmd.Flags().BoolVar(&opts.Index, "index", true, "Capture the updated task index into the DevSpecs index")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func newTaskCheckpointCmd() *cobra.Command {
	var opts taskCheckpointOptions
	opts.Dir = defaultTaskWorkspaceDir
	opts.Stage = "implemented"
	opts.Decision = "continue"
	opts.GitDiffMax = 12000
	opts.TestMax = 12000
	opts.Index = true

	cmd := &cobra.Command{
		Use:   "checkpoint <task-id|target>",
		Short: "Record a task checkpoint and update the task result",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskCheckpoint(cmd, args[0], opts)
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", defaultTaskWorkspaceDir, "Task workspace parent directory")
	cmd.Flags().StringVar(&opts.Target, "target", "", "Task slice or follow-up target ID/title/plan/result to append to; defaults to the first slice")
	cmd.Flags().StringVar(&opts.Slice, "slice", "", "Deprecated alias for --target")
	cmd.Flags().StringVar(&opts.Stage, "stage", opts.Stage, "Lifecycle stage: packed, planned, started, implemented, validated, done, blocked, completed, split, superseded, cancelled, rolled_back")
	cmd.Flags().StringVar(&opts.Decision, "decision", opts.Decision, "Decision gate: promote, improve, rework, rollback, block, complete, split, supersede, cancel, continue")
	cmd.Flags().StringVar(&opts.Note, "note", "", "Short checkpoint note; use - to read all of stdin")
	cmd.Flags().StringVar(&opts.NoteFile, "note-file", "", "Read the checkpoint note from a file instead of --note")
	cmd.Flags().StringVar(&opts.Description, "description", "", taskCheckpointDescriptionFlagUsage)
	cmd.Flags().StringVar(&opts.DescriptionFile, "description-file", "", "Read the checkpoint description from a file instead of --description")
	cmd.Flags().StringVar(&opts.Goal, "goal", "", "Checkpoint goal")
	cmd.Flags().StringArrayVar(&opts.Resources, "resource", nil, "Resource link/path to record; may be repeated")
	cmd.Flags().StringArrayVar(&opts.FilesRead, "file-read", nil, "File actually read; may be repeated")
	cmd.Flags().StringArrayVar(&opts.FilesEdited, "file-edited", nil, "File actually edited; may be repeated")
	cmd.Flags().StringArrayVar(&opts.TestsRead, "test-read", nil, "Test file actually read; may be repeated")
	cmd.Flags().StringArrayVar(&opts.TestsRun, "test-run", nil, "Test command actually run; may be repeated")
	cmd.Flags().StringArrayVar(&opts.RunLogs, "run-log", nil, "Read test/build/typecheck command evidence from a captured run log file; may be repeated")
	cmd.Flags().StringArrayVar(&opts.MissedFiles, "missed-file", nil, "Critical file DevSpecs missed; may be repeated")
	cmd.Flags().StringArrayVar(&opts.NoiseFiles, "noise-file", nil, "Distracting file DevSpecs included; may be repeated")
	cmd.Flags().StringArrayVar(&opts.Tasks, "task", nil, "Task/checklist item update; may be repeated")
	cmd.Flags().StringArrayVar(&opts.Learnings, "learning", nil, "Compact learning as type: summary or type|summary|confidence|applies_to|refs; may be repeated")
	cmd.Flags().StringVar(&opts.NextTarget, "next-target", "", "Recommended next task target")
	cmd.Flags().StringVar(&opts.NextDecision, "next-decision", "", "Recommended next decision gate")
	cmd.Flags().StringVar(&opts.DurableRecord, "durable-record", "", "Track closeout disposition: none, recorded, or deferred")
	cmd.Flags().StringArrayVar(&opts.DurableArtifacts, "durable-artifact", nil, "Repo-owned ADR, RFC, or PRD recorded by this track; may be repeated")
	cmd.Flags().StringArrayVar(&opts.Supersedes, "supersedes", nil, "Conflicting checkpoint event ID resolved by this checkpoint; repeat for every current head")
	cmd.Flags().BoolVar(&opts.GitDiff, "git-diff", false, "Include bounded git diff stat and changed-file evidence in checkpoint JSON")
	cmd.Flags().BoolVar(&opts.FromGit, "from-git", false, "Populate edited-file evidence from current git status and diff")
	cmd.Flags().IntVar(&opts.GitDiffMax, "git-diff-max-bytes", opts.GitDiffMax, "Maximum bytes of git diff stat evidence to keep")
	cmd.Flags().BoolVar(&opts.TestOutput, "capture-test-output", false, "Run --test-run commands and include bounded output evidence in checkpoint JSON")
	cmd.Flags().IntVar(&opts.TestMax, "test-output-max-bytes", opts.TestMax, "Maximum bytes of captured test command output to keep")
	cmd.Flags().BoolVar(&opts.Index, "index", true, "Capture the checkpoint into the DevSpecs index")
	cmd.Flags().BoolVar(&opts.Draft, "draft", false, "Preview checkpoint markdown and JSON without writing files or updating lifecycle state")
	cmd.Flags().BoolVar(&opts.AsJSON, "json", false, "Output as JSON")
	return cmd
}

func runTaskStart(cmd *cobra.Command, query string, opts taskStartOptions) error {
	out, confidence, err := createTaskWorkspace(cmd, query, opts)
	if err != nil {
		return err
	}
	if opts.AsJSON {
		var body bytes.Buffer
		enc := json.NewEncoder(&body)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			return taskStartOutputError(out, err)
		}
		n, err := cmd.OutOrStdout().Write(body.Bytes())
		if err == nil && n != body.Len() {
			err = io.ErrShortWrite
		}
		if err != nil {
			return taskStartOutputError(out, err)
		}
		return nil
	}
	if opts.Quick {
		if err := writeTaskQuickStartHuman(cmd.OutOrStdout(), out, confidence); err != nil {
			return taskStartOutputError(out, err)
		}
		return nil
	}
	if err := writeTaskStartHuman(cmd.OutOrStdout(), out, confidence); err != nil {
		return taskStartOutputError(out, err)
	}
	return nil
}

func createTaskWorkspace(cmd *cobra.Command, query string, opts taskStartOptions) (taskStartOutput, taskConfidence, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return taskStartOutput{}, taskConfidence{}, fmt.Errorf("task query is empty")
	}
	repoRoot, err := resolveTargetRepoRootContext(cmd.Context(), firstNonEmptyTaskString(opts.Repo, commandRepoTarget(cmd)))
	if err != nil {
		return taskStartOutput{}, taskConfidence{}, err
	}
	now := time.Now().UTC()
	taskID := strings.TrimSpace(opts.ID)
	if taskID == "" {
		taskID = generatedTaskID(query, now)
	}
	if err := validateTaskID(taskID); err != nil {
		return taskStartOutput{}, taskConfidence{}, err
	}
	profile, err := normalizeTaskProfile(opts.Profile)
	if err != nil {
		return taskStartOutput{}, taskConfidence{}, err
	}

	workspace := taskWorkspacePath(repoRoot, opts.Dir, taskID)
	series, err := resolveTaskStartSeries(repoRoot, opts.Dir, taskID, opts.Series, opts.Force)
	if err != nil {
		return taskStartOutput{}, taskConfidence{}, err
	}
	if err := validateTaskWorkspaceTarget(workspace, opts.Force); err != nil {
		return taskStartOutput{}, taskConfidence{}, err
	}
	if opts.Index {
		if err := preflightTaskIndexMutation(cmd); err != nil {
			return taskStartOutput{}, taskConfidence{}, err
		}
	}

	preflight, err := buildTaskPreflight(cmd, repoRoot, query, opts.NoRefresh)
	if err != nil {
		return taskStartOutput{}, taskConfidence{}, err
	}
	slices := taskSliceArtifacts(series, query, opts.Slices)
	firstSlice := firstTaskSliceArtifact(taskArtifactPaths{Slices: slices})
	relArtifacts := taskArtifactPaths{
		Series:     series,
		Index:      taskSeriesIndexFilename(series),
		FirstSlice: firstSlice.Plan,
		Result:     firstSlice.Result,
		Slices:     slices,
	}
	manifest := taskManifest{
		TaskID:            taskID,
		Series:            series,
		Profile:           profile,
		Query:             query,
		Status:            "packed",
		CreatedAt:         now.Format(time.RFC3339),
		RepoRoot:          repoRoot,
		Workspace:         filepath.ToSlash(workspace),
		WorkspaceID:       strings.TrimSpace(opts.WorkspaceLink.WorkspaceID),
		WorkspaceRoot:     strings.TrimSpace(opts.WorkspaceLink.WorkspaceRoot),
		ParentChange:      strings.TrimSpace(opts.WorkspaceLink.ParentChange),
		RepoAlias:         strings.TrimSpace(opts.WorkspaceLink.RepoAlias),
		Artifacts:         relArtifacts,
		Predicted:         preflight.Predicted,
		AdvisoryFiles:     preflight.AdvisoryFiles,
		FreshnessWarnings: preflight.FreshnessWarnings,
		RiskCards:         preflight.RiskCards,
		Confidence:        preflight.Confidence,
		Durability:        taskDurabilityReview{Required: !opts.Quick},
	}

	paths := taskAbsoluteArtifactPaths(workspace, relArtifacts)
	files := map[string][]byte{
		relArtifacts.Index: []byte(renderTaskIndex(manifest)),
	}
	for _, slice := range slices {
		files[slice.Plan] = []byte(renderTaskSlicePlan(manifest, slice))
		files[slice.Result] = []byte(renderTaskSliceResultTemplate(manifest, slice))
	}
	manifestBody, err := marshalTaskManifest(manifest)
	if err != nil {
		return taskStartOutput{}, taskConfidence{}, err
	}
	files[taskManifestFilename] = manifestBody
	manifestPath := filepath.Join(workspace, taskManifestFilename)
	if err := publishTaskWorkspace(cmd.Context(), workspace, opts.Force, files); err != nil {
		return taskStartOutput{}, taskConfidence{}, fmt.Errorf("publish task %s workspace %s: %w", taskID, workspace, err)
	}

	var indexed []string
	if opts.Index {
		requests := []taskCaptureRequest{
			{Path: paths.Index, Title: "Task " + taskID + " preflight", Status: "implementing"},
		}
		for _, slice := range slices {
			requests = append(requests, taskCaptureRequest{
				Path:   filepath.Join(workspace, slice.Plan),
				Title:  "Task " + taskID + " " + slice.ID + " plan: " + slice.Title,
				Status: "implementing",
			})
		}
		indexed, err = captureTaskArtifacts(cmd, repoRoot, requests)
		if err != nil {
			return taskStartOutput{}, taskConfidence{}, fmt.Errorf("task %s workspace was created at %s, but index capture failed: %w", taskID, workspace, err)
		}
	}

	out := taskStartOutput{
		TaskID:            taskID,
		Series:            series,
		Profile:           profile,
		Query:             query,
		Workspace:         workspace,
		IndexPath:         paths.Index,
		FirstSlicePath:    paths.FirstSlice,
		ResultPath:        paths.Result,
		Slices:            taskStartSliceOutputs(workspace, slices),
		ManifestPath:      manifestPath,
		IndexedPaths:      indexed,
		PrimaryFiles:      predictedFilePaths(preflight.Predicted.PrimaryFiles),
		TestFiles:         predictedFilePaths(preflight.Predicted.Tests),
		DocsConfigFiles:   predictedFilePaths(preflight.Predicted.DocsPlansConfig),
		NoiseRiskFiles:    predictedFilePaths(preflight.Predicted.NoiseRisks),
		AdvisoryFiles:     preflight.AdvisoryFiles,
		FreshnessWarnings: preflight.FreshnessWarnings,
		RiskCards:         preflight.RiskCards,
		PackCompleteness:  preflight.Confidence.PackCompleteness,
	}
	return out, preflight.Confidence, nil
}

func runTaskSliceAdd(cmd *cobra.Command, taskID, title string, opts taskArtifactAddOptions) error {
	taskID = strings.TrimSpace(taskID)
	if err := validateTaskID(taskID); err != nil {
		return err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return fmt.Errorf("slice title is empty")
	}
	opts.After = strings.TrimSpace(opts.After)
	opts.Reason = strings.TrimSpace(opts.Reason)
	if opts.After != "" {
		opts.Slice = opts.After
		return runTaskIterationAdd(cmd, taskID, title, opts)
	}
	if opts.Reason != "" {
		return fmt.Errorf("--reason requires --after; use `ds task slice add %s %q --after <slice> --reason %s`", taskID, title, opts.Reason)
	}
	repoRoot, workspace, manifest, err := loadTaskWorkspaceManifest(cmd, opts.Dir, taskID)
	if err != nil {
		return err
	}
	series := defaultTaskSeries(manifest.Series)
	slice := newTaskSliceArtifact(series, nextTaskSliceOrdinal(manifest), title, taskUsedSliceSlugs(manifest))
	manifest.Artifacts.Slices = append(manifest.Artifacts.Slices, slice)
	if manifest.Artifacts.FirstSlice == "" {
		manifest.Artifacts.FirstSlice = slice.Plan
	}
	if manifest.Artifacts.Result == "" {
		manifest.Artifacts.Result = slice.Result
	}
	return writeAddedTaskArtifact(cmd, repoRoot, workspace, manifest, slice, opts)
}

func runTaskIterationAdd(cmd *cobra.Command, taskID, title string, opts taskArtifactAddOptions) error {
	taskID = strings.TrimSpace(taskID)
	if err := validateTaskID(taskID); err != nil {
		return err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return fmt.Errorf("follow-up slice title is empty")
	}
	reason := strings.TrimSpace(opts.Reason)
	if reason == "" {
		reason = "improve"
	}
	repoRoot, workspace, manifest, err := loadTaskWorkspaceManifest(cmd, opts.Dir, taskID)
	if err != nil {
		return err
	}
	parent, err := taskSliceForCheckpoint(manifest, opts.Slice)
	if err != nil {
		return err
	}
	if strings.Contains(parent.ID, "-") {
		return fmt.Errorf("cannot add a follow-up slice under follow-up %q; choose a parent slice", parent.ID)
	}
	iteration := newTaskIterationArtifact(parent, nextTaskIterationOrdinal(manifest, parent.ID), title, reason, taskUsedSliceSlugs(manifest))
	manifest.Artifacts.Slices = append(manifest.Artifacts.Slices, iteration)
	return writeAddedTaskArtifact(cmd, repoRoot, workspace, manifest, iteration, opts)
}

func loadTaskWorkspaceManifest(cmd *cobra.Command, baseDir, taskID string) (string, string, taskManifest, error) {
	return loadTaskWorkspaceManifestForRepo(baseDir, taskID, commandRepoTarget(cmd))
}

func loadTaskWorkspaceManifestForRepo(baseDir, taskID, repoPath string) (string, string, taskManifest, error) {
	repoRoot, err := resolveTargetRepoRoot(repoPath)
	if err != nil {
		return "", "", taskManifest{}, err
	}
	var firstErr error
	for _, workspace := range taskWorkspaceSearchPaths(repoRoot, baseDir, taskID) {
		manifestPath := filepath.Join(workspace, taskManifestFilename)
		manifest, err := readTaskManifest(manifestPath)
		if err == nil {
			manifest, err = reconcileTaskManifestLifecycle(workspace, manifest)
			if err != nil {
				return "", "", taskManifest{}, fmt.Errorf("reconcile task checkpoint events: %w", err)
			}
			return repoRoot, workspace, manifest, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", "", taskManifest{}, err
		}
	}
	if firstErr == nil {
		firstErr = fmt.Errorf("read task manifest: %s", filepath.Join(taskWorkspacePath(repoRoot, baseDir, taskID), taskManifestFilename))
	}
	return "", "", taskManifest{}, firstErr
}

func writeAddedTaskArtifact(cmd *cobra.Command, repoRoot, workspace string, manifest taskManifest, slice taskSliceArtifact, opts taskArtifactAddOptions) error {
	if opts.Index {
		if err := preflightTaskIndexMutation(cmd); err != nil {
			return err
		}
	}
	indexPath := filepath.Join(workspace, manifest.Artifacts.Index)
	planPath := filepath.Join(workspace, slice.Plan)
	resultPath := filepath.Join(workspace, slice.Result)
	files := map[string]string{
		planPath:   renderTaskSlicePlan(manifest, slice),
		resultPath: renderTaskSliceResultTemplate(manifest, slice),
	}
	for path, body := range files {
		if err := writeNewTaskArtifactFile(path, body); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
	}
	manifestPath := filepath.Join(workspace, taskManifestFilename)
	if err := writeTaskManifest(manifestPath, manifest); err != nil {
		return err
	}

	var indexed []string
	var err error
	if opts.Index {
		indexed, err = captureTaskArtifacts(cmd, repoRoot, []taskCaptureRequest{
			{Path: indexPath, Title: "Task " + manifest.TaskID + " preflight", Status: "implementing"},
			{Path: planPath, Title: "Task " + manifest.TaskID + " " + slice.ID + " plan: " + slice.Title, Status: "implementing"},
		})
		if err != nil {
			return fmt.Errorf("task slice %s files were written at %s, but index capture failed; do not retry blindly: %w", slice.ID, workspace, err)
		}
	}

	out := taskArtifactAddOutput{
		TaskID:       manifest.TaskID,
		Series:       defaultTaskSeries(manifest.Series),
		Slice:        taskStartSliceOutput{ID: slice.ID, Title: slice.Title, PlanPath: planPath, ResultPath: resultPath},
		ManifestPath: manifestPath,
		IndexPath:    indexPath,
		IndexedPaths: indexed,
	}
	if opts.AsJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Added %s: %s\n", slice.ID, slice.Title)
	fmt.Fprintf(cmd.OutOrStdout(), "%s plan: %s\n", slice.ID, planPath)
	fmt.Fprintf(cmd.OutOrStdout(), "%s result: %s\n", slice.ID, resultPath)
	fmt.Fprintf(cmd.OutOrStdout(), "Preserved index: %s\n", indexPath)
	if len(indexed) > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "Indexed: %s\n", strings.Join(indexed, ", "))
	}
	return nil
}

func writeNewTaskArtifactFile(path, body string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("refusing to overwrite existing task artifact")
		}
		return err
	}
	defer file.Close()
	_, err = file.WriteString(body)
	return err
}

func runTaskSync(cmd *cobra.Command, taskID string, opts taskSyncOptions) error {
	taskID = strings.TrimSpace(taskID)
	if err := validateTaskID(taskID); err != nil {
		return err
	}
	repoRoot, workspace, manifest, err := loadTaskWorkspaceManifest(cmd, opts.Dir, taskID)
	if err != nil {
		return err
	}
	before := taskArtifactFreshnessWarnings(workspace, manifest)
	requests := taskSyncCaptureRequests(workspace, manifest)
	if len(requests) == 0 {
		return fmt.Errorf("no task artifacts found to sync for %s", taskID)
	}
	indexed, err := captureTaskArtifacts(cmd, repoRoot, requests)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	manifest.UpdatedAt = now.Format(time.RFC3339)
	manifestPath := filepath.Join(workspace, taskManifestFilename)
	if err := writeTaskManifest(manifestPath, manifest); err != nil {
		return err
	}

	out := taskSyncOutput{
		TaskID:       manifest.TaskID,
		Series:       defaultTaskSeries(manifest.Series),
		Profile:      defaultTaskProfile(manifest.Profile),
		Workspace:    workspace,
		ManifestPath: manifestPath,
		IndexedPaths: indexed,
	}
	if opts.Refresh {
		out.RefreshedArtifacts = taskArtifactRefreshes(before, manifest.UpdatedAt)
	} else {
		out.ArtifactFreshness = before
	}
	if opts.AsJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	verb := "Synced"
	if opts.Refresh {
		verb = "Refreshed"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s task workspace: %s\n", verb, workspace)
	fmt.Fprintf(cmd.OutOrStdout(), "Task ID: %s\n", out.TaskID)
	fmt.Fprintf(cmd.OutOrStdout(), "Series: %s\n", out.Series)
	fmt.Fprintf(cmd.OutOrStdout(), "Profile: %s\n", out.Profile)
	fmt.Fprintf(cmd.OutOrStdout(), "Manifest: %s\n", manifestPath)
	if len(before) > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "Freshened %d edited task artifact(s).\n", len(before))
	}
	if len(indexed) > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "Indexed: %s\n", strings.Join(indexed, ", "))
	}
	return nil
}

func runTaskNext(cmd *cobra.Command, taskID string, opts taskTargetOptions) error {
	ctx, err := loadTaskNextCompatibilityContext(cmd, taskID, opts)
	if err != nil {
		return err
	}
	out := taskTargetOutputFromContext(ctx, false)
	if opts.AsJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	return writeTaskTargetHuman(cmd.OutOrStdout(), "Next task target", out, false)
}

func loadTaskNextCompatibilityContext(cmd *cobra.Command, taskID string, opts taskTargetOptions) (taskTargetContext, error) {
	return loadThreadAwareResolvedTaskTargetContext(cmd, opts.Dir, taskID, "")
}

func loadThreadAwareResolvedTaskTargetContext(cmd *cobra.Command, baseDir, taskIDOrTarget, selector string) (taskTargetContext, error) {
	if strings.TrimSpace(selector) != "" {
		return loadResolvedTaskTargetContext(cmd, baseDir, taskIDOrTarget, selector)
	}
	target, found, err := resolveTaskThreadTarget(cmd, baseDir, taskIDOrTarget)
	if err != nil {
		return taskTargetContext{}, err
	}
	if !found {
		return loadResolvedTaskTargetContext(cmd, baseDir, taskIDOrTarget, selector)
	}
	return loadResolvedTaskTargetContext(cmd, baseDir, taskIDOrTarget, target)
}

func resolveTaskThreadTarget(cmd *cobra.Command, baseDir, taskID string) (string, bool, error) {
	location, found, err := findRepoThreadOwnerLocationMode(cmd, strings.TrimSpace(taskID), baseDir, false)
	if err != nil {
		return "", true, err
	}
	if !found {
		return "", false, nil
	}
	if _, err := os.Stat(location.DefinitionPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", true, err
	}
	status, err := deriveThreadStatus(cmd, location)
	if err != nil {
		return "", true, err
	}
	lane, closeout, err := selectThreadApplyLane(status, "", "")
	if err != nil {
		return "", true, err
	}
	if closeout {
		if location.Kind != threadOwnerTask {
			return "", true, fmt.Errorf("workspace change %q has completed all assigned threads", location.ChangeID)
		}
		manifest, manifestErr := readTaskManifest(filepath.Join(location.TaskWorkspace, taskManifestFilename))
		if manifestErr != nil {
			return "", true, manifestErr
		}
		return defaultTaskSeries(manifest.Series) + "00", true, nil
	}
	target := *lane.CurrentTarget
	if !strings.EqualFold(target.TaskID, strings.TrimSpace(taskID)) {
		return "", true, fmt.Errorf(
			"task %q has no singular runnable target in its workspace thread graph; current target %s belongs to task %q\nInspect: %s",
			taskID,
			threadStatusTargetAddress(target),
			target.TaskID,
			threadOwnerStatusCommand(status.Owner),
		)
	}
	return target.Target, true, nil
}

func runTaskShow(cmd *cobra.Command, taskID string, opts taskTargetOptions) error {
	ctx, err := loadThreadAwareResolvedTaskTargetContext(cmd, opts.Dir, taskID, opts.Target)
	if err != nil {
		return err
	}
	out := taskTargetOutputFromContext(ctx, true)
	if opts.AsJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	return writeTaskTargetHuman(cmd.OutOrStdout(), "Task target", out, true)
}

func runTaskPrompt(cmd *cobra.Command, taskID string, opts taskTargetOptions) error {
	ctx, err := loadThreadAwareResolvedTaskTargetContext(cmd, opts.Dir, taskID, opts.Target)
	if err != nil {
		return err
	}
	target := taskTargetOutputFromContext(ctx, true)
	priorEvidence := taskPriorSliceEvidenceForPrompt(ctx.RepoRoot, ctx.Manifest.TaskID, ctx.Slice.ID)
	prompt := renderTaskAgentPrompt(ctx, target, priorEvidence)
	out := taskPromptOutput{
		TaskID:             target.TaskID,
		Target:             target.Target,
		Prompt:             prompt,
		TargetContext:      target,
		SiblingTargets:     target.SiblingTargets,
		PriorSliceEvidence: priorEvidence,
	}
	if opts.AsJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	_, err = fmt.Fprint(cmd.OutOrStdout(), prompt)
	return err
}

func runTaskStartTarget(cmd *cobra.Command, taskID string, opts taskTargetStateOptions) error {
	ctx, err := loadThreadAwareResolvedTaskTargetContext(cmd, opts.Dir, taskID, opts.Target)
	if err != nil {
		return err
	}
	return runTaskDecide(cmd, ctx.Manifest.TaskID, taskDecideOptions{
		Dir:      opts.Dir,
		Target:   ctx.Slice.ID,
		Stage:    "started",
		Decision: "continue",
		Index:    opts.Index,
		AsJSON:   opts.AsJSON,
	})
}

func runTaskFinish(cmd *cobra.Command, taskID string, opts taskTargetStateOptions) error {
	ctx, err := loadThreadAwareResolvedTaskTargetContext(cmd, opts.Dir, taskID, opts.Target)
	if err != nil {
		return err
	}
	decision := strings.TrimSpace(opts.Decision)
	if decision == "" {
		return fmt.Errorf("decision is required")
	}
	if !isAllowedValue(decision, taskDecisions) {
		return fmt.Errorf("invalid decision %q; valid values: %s", decision, strings.Join(taskDecisions, ", "))
	}
	stage := strings.TrimSpace(opts.Stage)
	if stage == "" {
		stage = taskStageForDecision(decision)
	}
	if stage == "" {
		if strings.EqualFold(decision, "continue") {
			stage = "started"
		} else {
			stage = "implemented"
		}
	}
	return runTaskDecide(cmd, ctx.Manifest.TaskID, taskDecideOptions{
		Dir:      opts.Dir,
		Target:   ctx.Slice.ID,
		Stage:    stage,
		Decision: decision,
		Index:    opts.Index,
		AsJSON:   opts.AsJSON,
	})
}

func runTaskAudit(cmd *cobra.Command, taskID string, opts taskAuditOptions) error {
	ctx, err := loadThreadAwareResolvedTaskTargetContext(cmd, opts.Dir, taskID, opts.Target)
	if err != nil {
		return err
	}
	out, err := buildTaskAuditOutput(ctx, opts.GitDiff)
	if err != nil {
		return err
	}
	if opts.AsJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	return writeTaskAuditHuman(cmd.OutOrStdout(), out)
}

func runTaskStatus(cmd *cobra.Command, taskID string, opts taskStatusOptions) error {
	taskID = strings.TrimSpace(taskID)
	if err := validateTaskID(taskID); err != nil {
		return err
	}
	_, workspace, manifest, err := loadTaskWorkspaceManifest(cmd, opts.Dir, taskID)
	if err != nil {
		return err
	}
	out := taskStatusFromManifest(manifest, commandRepoTarget(cmd))
	out.ArtifactFreshness = taskArtifactFreshnessWarnings(workspace, manifest)
	if err := applyTaskStatusThreadSelection(cmd, opts, manifest, &out); err != nil {
		return err
	}
	if opts.AsJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	return writeTaskStatusHuman(cmd.OutOrStdout(), out)
}

func applyTaskStatusThreadSelection(cmd *cobra.Command, opts taskStatusOptions, manifest taskManifest, out *taskStatusOutput) error {
	location, found, err := findRepoThreadOwnerLocationMode(cmd, manifest.TaskID, opts.Dir, false)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if _, err := os.Stat(location.DefinitionPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	status, err := deriveThreadStatus(cmd, location)
	if err != nil {
		return err
	}
	out.ThreadStatusCommand = threadOwnerStatusCommand(status.Owner)
	out.ThreadApplyCommands = threadRunnableApplyCommands(status)

	var matching []threadStatusLane
	for _, lane := range status.Threads {
		if lane.CurrentTarget == nil || (lane.State != threadStateReady && lane.State != threadStateActive) {
			continue
		}
		if strings.EqualFold(lane.CurrentTarget.TaskID, manifest.TaskID) {
			matching = append(matching, lane)
		}
	}
	if len(matching) == 1 {
		target := *matching[0].CurrentTarget
		slice, sliceErr := taskSliceForCheckpoint(manifest, target.Target)
		if sliceErr != nil {
			return sliceErr
		}
		out.NextTarget = target.Target
		out.NextTitle = target.Title
		out.NextKind = slice.Kind
		out.NextCommand = threadOwnerApplyCommand(status.Owner, matching[0].Key)
		return nil
	}
	if location.Kind == threadOwnerTask && allThreadLanesCompleted(status.Threads) && len(status.UnassignedTargets) == 0 {
		return nil
	}
	clearTaskStatusNext(out)
	return nil
}

func clearTaskStatusNext(out *taskStatusOutput) {
	out.NextTarget = ""
	out.NextTitle = ""
	out.NextKind = ""
	out.NextCommand = ""
}

func taskStatusFromManifest(manifest taskManifest, repoPath string) taskStatusOutput {
	out := taskStatusOutput{
		TaskID:               manifest.TaskID,
		Series:               defaultTaskSeries(manifest.Series),
		Profile:              defaultTaskProfile(manifest.Profile),
		WorkspaceID:          manifest.WorkspaceID,
		WorkspaceRoot:        manifest.WorkspaceRoot,
		ParentChange:         manifest.ParentChange,
		RepoAlias:            manifest.RepoAlias,
		Status:               manifest.Status,
		Decision:             manifest.Decision,
		UpdatedAt:            manifest.UpdatedAt,
		LatestCheckpointID:   manifest.LatestCheckpointID,
		LatestCheckpoint:     manifest.LatestCheckpoint,
		LatestCheckpointJSON: manifest.LatestCheckpointJSON,
		LifecycleDiagnostics: manifest.LifecycleDiagnostics,
		LifecycleConflicts:   manifest.LifecycleConflicts,
	}
	if manifest.Durability.Required {
		durability := manifest.Durability
		out.Durability = &durability
	}
	if next, err := taskNextSlice(manifest); err == nil {
		out.NextTarget = next.ID
		out.NextTitle = next.Title
		out.NextKind = next.Kind
		out.NextCommand = applyCommandLabel(manifest.TaskID, "", repoPath)
	}
	for _, slice := range manifest.Artifacts.Slices {
		out.Slices = append(out.Slices, taskStatusSliceOutput{
			ID:                   slice.ID,
			Title:                slice.Title,
			Kind:                 slice.Kind,
			ParentID:             slice.ParentID,
			Reason:               slice.Reason,
			Stage:                slice.Stage,
			Decision:             slice.Decision,
			UpdatedAt:            slice.UpdatedAt,
			LatestCheckpointID:   slice.LatestCheckpointID,
			LatestCheckpoint:     slice.LatestCheckpoint,
			LatestCheckpointJSON: slice.LatestCheckpointJSON,
			Plan:                 slice.Plan,
			Result:               slice.Result,
		})
	}
	return out
}

func writeTaskStatusHuman(out io.Writer, status taskStatusOutput) error {
	fmt.Fprintf(out, "Task ID: %s\n", status.TaskID)
	fmt.Fprintf(out, "Series: %s\n", status.Series)
	if status.Profile != "" {
		fmt.Fprintf(out, "Profile: %s\n", status.Profile)
	}
	if hasTaskWorkspaceLink(taskWorkspaceLink{
		WorkspaceID:   status.WorkspaceID,
		WorkspaceRoot: status.WorkspaceRoot,
		ParentChange:  status.ParentChange,
		RepoAlias:     status.RepoAlias,
	}) {
		fmt.Fprintf(out, "Workspace ID: %s\n", status.WorkspaceID)
		fmt.Fprintf(out, "Workspace Root: %s\n", status.WorkspaceRoot)
		fmt.Fprintf(out, "Parent Change: %s\n", status.ParentChange)
		fmt.Fprintf(out, "Repo Alias: %s\n", status.RepoAlias)
	}
	fmt.Fprintf(out, "Status: %s\n", emptyAsDash(status.Status))
	if status.Decision != "" {
		fmt.Fprintf(out, "Decision: %s\n", status.Decision)
	}
	if status.UpdatedAt != "" {
		fmt.Fprintf(out, "Updated At: %s\n", status.UpdatedAt)
	}
	if status.NextTarget != "" {
		fmt.Fprintf(out, "Next: %s", status.NextTarget)
		if status.NextTitle != "" {
			fmt.Fprintf(out, " - %s", status.NextTitle)
		}
		if status.NextKind != "" {
			fmt.Fprintf(out, " [%s]", status.NextKind)
		}
		fmt.Fprintln(out)
		if status.NextCommand != "" {
			fmt.Fprintf(out, "Run: %s\n", status.NextCommand)
		}
	}
	if status.ThreadStatusCommand != "" {
		if status.NextTarget == "" {
			fmt.Fprintln(out, "Named threads: no singular next target")
		}
		fmt.Fprintf(out, "Inspect: %s\n", status.ThreadStatusCommand)
		if status.NextTarget == "" && len(status.ThreadApplyCommands) > 0 {
			fmt.Fprintln(out, "Run one:")
			for _, command := range status.ThreadApplyCommands {
				fmt.Fprintf(out, "  %s\n", command)
			}
		}
	}
	if status.LatestCheckpoint != "" {
		fmt.Fprintf(out, "Latest Checkpoint: %s\n", status.LatestCheckpoint)
	}
	if status.LatestCheckpointID != "" {
		fmt.Fprintf(out, "Latest Checkpoint ID: %s\n", status.LatestCheckpointID)
	}
	if status.LatestCheckpointJSON != "" {
		fmt.Fprintf(out, "Latest Checkpoint JSON: %s\n", status.LatestCheckpointJSON)
	}
	if status.Durability != nil && status.Durability.Required {
		disposition := emptyAsDash(status.Durability.Disposition)
		fmt.Fprintf(out, "Durable Record: %s\n", disposition)
		for _, artifact := range status.Durability.Artifacts {
			fmt.Fprintf(out, "  - %s\n", artifact)
		}
		if status.Durability.DeferredTarget != "" {
			fmt.Fprintf(out, "Durable Record Deferred To: %s\n", status.Durability.DeferredTarget)
		}
	}
	for _, diagnostic := range status.LifecycleDiagnostics {
		fmt.Fprintf(out, "Lifecycle diagnostic: %s\n", diagnostic)
	}
	for _, conflict := range status.LifecycleConflicts {
		fmt.Fprintf(out, "Lifecycle conflict: %s heads=%s\n", conflict.Target, strings.Join(conflict.HeadCheckpointIDs, ","))
	}
	if len(status.ArtifactFreshness) > 0 {
		writeTaskArtifactFreshnessHuman(out, status.TaskID, status.ArtifactFreshness)
	}
	for _, slice := range status.Slices {
		fmt.Fprintf(out, "%s: %s", slice.ID, slice.Title)
		if slice.Kind != "" {
			fmt.Fprintf(out, " [%s]", slice.Kind)
		}
		if slice.ParentID != "" {
			fmt.Fprintf(out, " parent=%s", slice.ParentID)
		}
		if slice.Stage != "" {
			fmt.Fprintf(out, " stage=%s", slice.Stage)
		}
		if slice.Decision != "" {
			fmt.Fprintf(out, " decision=%s", slice.Decision)
		}
		if slice.LatestCheckpoint != "" {
			fmt.Fprintf(out, " checkpoint=%s", slice.LatestCheckpoint)
		}
		if slice.LatestCheckpointID != "" {
			fmt.Fprintf(out, " checkpoint_id=%s", slice.LatestCheckpointID)
		}
		fmt.Fprintln(out)
	}
	return nil
}

func writeTaskArtifactFreshnessHuman(out io.Writer, taskID string, warnings []taskArtifactFreshness) {
	if len(warnings) == 0 {
		return
	}
	fmt.Fprintln(out, "Task artifact capture refresh needed:")
	for _, warning := range warnings {
		next := strings.TrimSpace(warning.NextCommand)
		if next == "" {
			next = "ds task refresh " + taskID
		}
		fmt.Fprintf(out, "  - %s was edited after the last task state/capture timestamp", warning.Path)
		if warning.StateUpdatedAt != "" {
			fmt.Fprintf(out, " (%s)", warning.StateUpdatedAt)
		}
		fmt.Fprintln(out, ".")
		fmt.Fprintf(out, "    checkpoint events remain lifecycle authority; run `%s` to recapture edited docs without rewriting them.\n", next)
	}
}

func runTaskDecide(cmd *cobra.Command, taskID string, opts taskDecideOptions) error {
	resolvedTaskID, resolvedTarget, err := resolveTaskTargetArgument(cmd, opts.Dir, taskID, opts.Target)
	if err != nil {
		return err
	}
	taskID = strings.TrimSpace(resolvedTaskID)
	if strings.TrimSpace(opts.Target) == "" && resolvedTarget != "" {
		opts.Target = resolvedTarget
	}
	if err := validateTaskID(taskID); err != nil {
		return err
	}
	target := strings.TrimSpace(opts.Target)
	if target == "" {
		return fmt.Errorf("decision target is required")
	}
	decision := strings.TrimSpace(opts.Decision)
	if decision == "" {
		return fmt.Errorf("decision is required")
	}
	if !isAllowedValue(decision, taskDecisions) {
		return fmt.Errorf("invalid decision %q; valid values: %s", decision, strings.Join(taskDecisions, ", "))
	}
	stage := strings.TrimSpace(opts.Stage)
	if stage == "" {
		stage = taskStageForDecision(decision)
	}
	if stage != "" && !isAllowedValue(stage, taskLifecycleStages) {
		return fmt.Errorf("invalid stage %q; valid values: %s", stage, strings.Join(taskLifecycleStages, ", "))
	}

	repoRoot, _, manifest, err := loadTaskWorkspaceManifest(cmd, opts.Dir, taskID)
	if err != nil {
		return err
	}
	targetID := target
	if isTaskSeriesTarget(manifest, target) {
		if manifest.Durability.Required {
			return fmt.Errorf("task-series closeout requires `ds task checkpoint %s --target %s00 --stage completed --decision complete --durable-record <none|recorded|deferred>`", taskID, defaultTaskSeries(manifest.Series))
		}
		targetID = defaultTaskSeries(manifest.Series) + "00"
	} else {
		slice, err := taskSliceForCheckpoint(manifest, target)
		if err != nil {
			return err
		}
		targetID = slice.ID
	}
	if stage == "" {
		stage, _ = taskStateForTarget(manifest, targetID)
		if stage == "" {
			stage = "implemented"
		}
	}
	originalOutput := cmd.OutOrStdout()
	cmd.SetOut(io.Discard)
	err = runTaskCheckpoint(cmd, taskID, taskCheckpointOptions{
		Dir:         opts.Dir,
		Target:      targetID,
		Stage:       stage,
		Decision:    decision,
		Goal:        fmt.Sprintf("Record compatibility lifecycle update for `%s`.", targetID),
		Description: "Lifecycle state recorded through a compatibility command.",
		Index:       opts.Index,
	})
	cmd.SetOut(originalOutput)
	if err != nil {
		return err
	}
	_, workspace, manifest, err := loadTaskWorkspaceManifest(cmd, opts.Dir, taskID)
	if err != nil {
		return err
	}
	stage, decision = taskStateForTarget(manifest, targetID)
	manifestPath := filepath.Join(workspace, taskManifestFilename)
	indexPath := filepath.Join(workspace, manifest.Artifacts.Index)
	var indexed []string
	if opts.Index {
		indexed = []string{taskRelativePath(repoRoot, indexPath)}
	}

	out := taskDecideOutput{
		TaskID:       manifest.TaskID,
		Series:       defaultTaskSeries(manifest.Series),
		Target:       targetID,
		Stage:        stage,
		Decision:     decision,
		ManifestPath: manifestPath,
		IndexPath:    indexPath,
		IndexedPaths: indexed,
	}
	if opts.AsJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Updated %s: stage=%s decision=%s\n", targetID, emptyAsDash(stage), decision)
	fmt.Fprintf(cmd.OutOrStdout(), "Manifest: %s\n", manifestPath)
	fmt.Fprintf(cmd.OutOrStdout(), "Index: %s\n", indexPath)
	return nil
}

type taskAbsolutePaths struct {
	Index      string
	FirstSlice string
	Result     string
}

func taskAbsoluteArtifactPaths(workspace string, rel taskArtifactPaths) taskAbsolutePaths {
	return taskAbsolutePaths{
		Index:      filepath.Join(workspace, rel.Index),
		FirstSlice: filepath.Join(workspace, rel.FirstSlice),
		Result:     filepath.Join(workspace, rel.Result),
	}
}

type taskTargetContext struct {
	RepoRoot          string
	RepoArg           string
	Workspace         string
	ManifestPath      string
	IndexPath         string
	Manifest          taskManifest
	Slice             taskSliceArtifact
	SiblingTargets    []string
	ArtifactFreshness []taskArtifactFreshness
}

type taskTargetAddressMatch struct {
	TaskID string
	Target string
	Title  string
	Plan   string
}

func loadResolvedTaskTargetContext(cmd *cobra.Command, baseDir, taskIDOrTarget, selector string) (taskTargetContext, error) {
	return loadResolvedTaskTargetContextForRepo(baseDir, taskIDOrTarget, selector, commandRepoTarget(cmd))
}

func loadResolvedTaskTargetContextForRepo(baseDir, taskIDOrTarget, selector, repoPath string) (taskTargetContext, error) {
	taskID, target, err := resolveTaskTargetArgumentForRepo(baseDir, taskIDOrTarget, selector, repoPath)
	if err != nil {
		return taskTargetContext{}, err
	}
	return loadTaskTargetContextForRepo(baseDir, taskID, target, repoPath)
}

func resolveTaskTargetArgument(cmd *cobra.Command, baseDir, taskIDOrTarget, selector string) (string, string, error) {
	return resolveTaskTargetArgumentForRepo(baseDir, taskIDOrTarget, selector, commandRepoTarget(cmd))
}

func resolveTaskTargetArgumentForRepo(baseDir, taskIDOrTarget, selector, repoPath string) (string, string, error) {
	taskIDOrTarget = strings.TrimSpace(taskIDOrTarget)
	selector = strings.TrimSpace(selector)
	if selector != "" {
		return taskIDOrTarget, selector, nil
	}
	if taskIDOrTarget == "" {
		return "", "", fmt.Errorf("task id is empty")
	}
	if validateTaskID(taskIDOrTarget) == nil {
		if _, _, _, err := loadTaskWorkspaceManifestForRepo(baseDir, taskIDOrTarget, repoPath); err == nil {
			return taskIDOrTarget, "", nil
		}
	}
	matches, err := findTaskTargetAddressMatchesForRepo(baseDir, taskIDOrTarget, repoPath)
	if err != nil {
		return "", "", err
	}
	switch len(matches) {
	case 0:
		return taskIDOrTarget, "", nil
	case 1:
		return matches[0].TaskID, matches[0].Target, nil
	default:
		var labels []string
		for _, match := range matches {
			label := match.TaskID + ":" + match.Target
			if match.Title != "" {
				label += " (" + match.Title + ")"
			}
			labels = append(labels, label)
		}
		return "", "", fmt.Errorf("ambiguous task target %q; matches: %s; use a task id with --target", taskIDOrTarget, strings.Join(labels, ", "))
	}
}

func findTaskTargetAddressMatchesForRepo(baseDir, selector, repoPath string) ([]taskTargetAddressMatch, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return nil, nil
	}
	repoRoot, err := resolveTargetRepoRoot(repoPath)
	if err != nil {
		return nil, err
	}
	var matches []taskTargetAddressMatch
	for _, parent := range taskWorkspaceSearchParents(repoRoot, baseDir) {
		entries, err := os.ReadDir(parent)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("read task workspaces: %w", err)
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			manifestPath := filepath.Join(parent, entry.Name(), taskManifestFilename)
			if _, err := os.Stat(manifestPath); err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return nil, err
			}
			manifest, err := readTaskManifest(manifestPath)
			if err != nil {
				continue
			}
			taskID := strings.TrimSpace(manifest.TaskID)
			if taskID == "" {
				taskID = entry.Name()
			}
			for _, slice := range taskSyncSlices(manifest) {
				if !taskSliceMatchesSelector(slice, selector) {
					continue
				}
				matches = append(matches, taskTargetAddressMatch{
					TaskID: taskID,
					Target: slice.ID,
					Title:  slice.Title,
					Plan:   slice.Plan,
				})
			}
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].TaskID == matches[j].TaskID {
			return matches[i].Target < matches[j].Target
		}
		return matches[i].TaskID < matches[j].TaskID
	})
	return matches, nil
}

func loadTaskTargetContextForRepo(baseDir, taskID, selector, repoPath string) (taskTargetContext, error) {
	taskID = strings.TrimSpace(taskID)
	if err := validateTaskID(taskID); err != nil {
		return taskTargetContext{}, err
	}
	repoRoot, workspace, manifest, err := loadTaskWorkspaceManifestForRepo(baseDir, taskID, repoPath)
	if err != nil {
		return taskTargetContext{}, err
	}
	var slice taskSliceArtifact
	if strings.TrimSpace(selector) == "" {
		slice, err = taskNextSlice(manifest)
	} else {
		slice, err = taskSliceForCheckpoint(manifest, selector)
	}
	if err != nil {
		return taskTargetContext{}, err
	}
	return taskTargetContext{
		RepoRoot:          repoRoot,
		RepoArg:           strings.TrimSpace(repoPath),
		Workspace:         workspace,
		ManifestPath:      filepath.Join(workspace, taskManifestFilename),
		IndexPath:         filepath.Join(workspace, manifest.Artifacts.Index),
		Manifest:          manifest,
		Slice:             slice,
		SiblingTargets:    taskSiblingTargetIDs(manifest, slice.ID),
		ArtifactFreshness: taskArtifactFreshnessWarnings(workspace, manifest),
	}, nil
}

func taskTargetOutputFromContext(ctx taskTargetContext, includePlanBody bool) taskTargetOutput {
	planPath := filepath.Join(ctx.Workspace, filepath.FromSlash(ctx.Slice.Plan))
	resultPath := filepath.Join(ctx.Workspace, filepath.FromSlash(ctx.Slice.Result))
	out := taskTargetOutput{
		TaskID:            ctx.Manifest.TaskID,
		Series:            defaultTaskSeries(ctx.Manifest.Series),
		Profile:           defaultTaskProfile(ctx.Manifest.Profile),
		WorkspaceID:       ctx.Manifest.WorkspaceID,
		WorkspaceRoot:     ctx.Manifest.WorkspaceRoot,
		ParentChange:      ctx.Manifest.ParentChange,
		RepoAlias:         ctx.Manifest.RepoAlias,
		Query:             ctx.Manifest.Query,
		Workspace:         ctx.Workspace,
		IndexPath:         ctx.IndexPath,
		Target:            ctx.Slice.ID,
		Title:             ctx.Slice.Title,
		Kind:              ctx.Slice.Kind,
		ParentID:          ctx.Slice.ParentID,
		Reason:            ctx.Slice.Reason,
		Stage:             ctx.Slice.Stage,
		Decision:          ctx.Slice.Decision,
		PlanPath:          planPath,
		ResultPath:        resultPath,
		SiblingTargets:    ctx.SiblingTargets,
		ArtifactFreshness: ctx.ArtifactFreshness,
	}
	if includePlanBody {
		if data, err := os.ReadFile(planPath); err == nil {
			out.PlanBody = string(data)
		}
	}
	return out
}

func writeTaskTargetHuman(out io.Writer, title string, target taskTargetOutput, includePlanBody bool) error {
	fmt.Fprintf(out, "%s: %s\n", title, target.Target)
	fmt.Fprintf(out, "Task ID: %s\n", target.TaskID)
	fmt.Fprintf(out, "Series: %s\n", target.Series)
	if target.Profile != "" {
		fmt.Fprintf(out, "Profile: %s\n", target.Profile)
	}
	if hasTaskWorkspaceLink(taskWorkspaceLink{
		WorkspaceID:   target.WorkspaceID,
		WorkspaceRoot: target.WorkspaceRoot,
		ParentChange:  target.ParentChange,
		RepoAlias:     target.RepoAlias,
	}) {
		fmt.Fprintf(out, "Workspace ID: %s\n", target.WorkspaceID)
		fmt.Fprintf(out, "Workspace Root: %s\n", target.WorkspaceRoot)
		fmt.Fprintf(out, "Parent Change: %s\n", target.ParentChange)
		fmt.Fprintf(out, "Repo Alias: %s\n", target.RepoAlias)
	}
	fmt.Fprintf(out, "Title: %s\n", target.Title)
	fmt.Fprintf(out, "Stage: %s\n", emptyAsDash(target.Stage))
	fmt.Fprintf(out, "Decision: %s\n", emptyAsDash(target.Decision))
	fmt.Fprintf(out, "Plan: %s\n", target.PlanPath)
	fmt.Fprintf(out, "Result: %s\n", target.ResultPath)
	if len(target.SiblingTargets) > 0 {
		fmt.Fprintf(out, "Out-of-scope sibling targets: %s\n", strings.Join(target.SiblingTargets, ", "))
	}
	if len(target.ArtifactFreshness) > 0 {
		writeTaskArtifactFreshnessHuman(out, target.TaskID, target.ArtifactFreshness)
	}
	if includePlanBody && target.PlanBody != "" {
		fmt.Fprintln(out)
		fmt.Fprintln(out, "Plan body:")
		fmt.Fprintln(out, target.PlanBody)
	}
	return nil
}

func renderTaskAgentPrompt(ctx taskTargetContext, target taskTargetOutput, priorEvidence []taskAdvisoryFile) string {
	if target.Kind == "closeout" {
		return renderTaskCloseoutPrompt(ctx, target, priorEvidence)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are working on DevSpecs task %s target %s only.\n\n", target.TaskID, target.Target)
	fmt.Fprintln(&b, "Boundary:")
	fmt.Fprintln(&b, "```yaml")
	fmt.Fprintln(&b, "devspecs:")
	fmt.Fprintf(&b, "  task_id: %s\n", target.TaskID)
	fmt.Fprintf(&b, "  target: %s\n", target.Target)
	fmt.Fprintf(&b, "  allowed_scope: %s\n", strings.TrimSpace(firstNonEmptyTaskString(target.Kind, "slice")))
	fmt.Fprintf(&b, "  plan: %s\n", filepath.ToSlash(taskRelativePath(ctx.RepoRoot, target.PlanPath)))
	fmt.Fprintf(&b, "  result: %s\n", filepath.ToSlash(taskRelativePath(ctx.RepoRoot, target.ResultPath)))
	if len(target.SiblingTargets) > 0 {
		fmt.Fprintln(&b, "  must_not_implement:")
		for _, sibling := range target.SiblingTargets {
			fmt.Fprintf(&b, "    - %s\n", sibling)
		}
	}
	fmt.Fprintln(&b, "```")
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, "Goal: %s\n\n", target.Title)
	writeTaskPromptRiskCards(&b, ctx.Manifest.RiskCards)
	writeTaskPromptAdvisoryFiles(&b, ctx.Manifest.AdvisoryFiles)
	writeTaskPromptPriorSliceEvidence(&b, priorEvidence)
	fmt.Fprintln(&b, "Do not implement sibling slices, future slices, or the full task track. Stop after this target's acceptance checks are satisfied.")
	checkpointCommand := fmt.Sprintf("ds task checkpoint %s --target %s", target.TaskID, target.Target)
	if strings.TrimSpace(ctx.RepoArg) != "" {
		checkpointCommand += " --repo " + commandArg(ctx.RepoArg)
	}
	fmt.Fprintf(&b, "Record the outcome in `%s` or with `%s`.\n", filepath.ToSlash(taskRelativePath(ctx.RepoRoot, target.ResultPath)), checkpointCommand)
	fmt.Fprintln(&b, "Checkpoint fields that matter for handoff: `--next-target` and `--next-decision` record what should run next, `--missed-file` and `--noise-file` record what the packed context got wrong, and `--from-git` fills edited-file evidence from the worktree.")
	fmt.Fprintf(&b, "Validated completion example: `%s --stage validated --decision promote --from-git --test-run \"<command>\"`\n", checkpointCommand)
	fmt.Fprintln(&b, "Checklist edits are useful notes, but lifecycle state should be recorded with `ds task checkpoint`; legacy `finish` and `decide` shortcuts are compatibility-only.")
	fmt.Fprintln(&b, "Command roles: use `ds find` to discover and pack evidence, `ds task status` to inspect lifecycle, `ds apply` to emit the current bounded prompt, and `ds workspace trace` only for known workspace change/task links. In trace output, `status` and `index_status` are separate signals.")
	fmt.Fprintln(&b, "At the end, recommend exactly one decision: promote, improve, rework, rollback, or block.")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "Completion contract:")
	fmt.Fprintf(&b, "- Attempted slice: `%s` - %s\n", target.Target, target.Title)
	fmt.Fprintln(&b, "- Gate tested: which decision gate you were trying to earn")
	fmt.Fprintln(&b, "- What changed: files, behavior, docs, or plan updates")
	fmt.Fprintln(&b, "- Evidence for decision: tests, reads, diffs, screenshots, or explicit misses/noise")
	fmt.Fprintln(&b, "- What remains: unresolved risks, known misses, or follow-up scope")
	fmt.Fprintln(&b, "- Next iteration: promote to next slice, improve as <slice>-1, rework, rollback, or block")
	fmt.Fprintln(&b)
	if target.PlanBody != "" {
		fmt.Fprintln(&b, "Target plan:")
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, target.PlanBody)
	}
	return b.String()
}

func renderTaskCloseoutPrompt(ctx taskTargetContext, target taskTargetOutput, priorEvidence []taskAdvisoryFile) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are closing DevSpecs task %s at track target %s. Do not implement more product work.\n\n", target.TaskID, target.Target)
	fmt.Fprintln(&b, "Review the completed slice receipts once for institutional knowledge that should survive task pruning.")
	fmt.Fprintln(&b, "A durable record is warranted when the track settled a cross-system boundary or contract, a costly-to-reverse choice, a dependency/protocol/storage/security/privacy/performance policy, real alternatives with rationale, or context a future track will need to understand why.")
	fmt.Fprintln(&b, "Skip local, obvious, reversible implementation details.")
	fmt.Fprintln(&b)
	writeTaskPromptPriorSliceEvidence(&b, priorEvidence)
	repoArg := ""
	if strings.TrimSpace(ctx.RepoArg) != "" {
		repoArg = " --repo " + commandArg(ctx.RepoArg)
	}
	fmt.Fprintln(&b, "Choose exactly one disposition:")
	fmt.Fprintf(&b, "- none: `ds task checkpoint %s --target %s --stage completed --decision complete --durable-record none%s`\n", target.TaskID, target.Target, repoArg)
	fmt.Fprintf(&b, "- recorded: create or finish repo-owned ADR/RFC/PRD files, then run `ds task checkpoint %s --target %s --stage completed --decision complete --durable-record recorded --durable-artifact <path>%s`\n", target.TaskID, target.Target, repoArg)
	fmt.Fprintf(&b, "- deferred: `ds task checkpoint %s --target %s --stage completed --decision complete --durable-record deferred --next-target <target>%s`\n", target.TaskID, target.Target, repoArg)
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "Checkpoint fields that matter for handoff: `--durable-record` and `--durable-artifact` record where the institutional knowledge landed, `--next-target` and `--next-decision` record what should run next when the disposition is deferred, and `--missed-file` and `--noise-file` record what the packed context got wrong.")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "Use `ds compose adr|rfc|prd \"<title>\" --from-task "+target.TaskID+" --target "+target.Target+repoArg+"` when a new durable draft is needed. Complete its placeholders before recording it.")
	fmt.Fprintln(&b, "ADR formats: Nygard for compact records; MADR for explicit option comparison; Y-Statement for the shortest reviewable choice; Outcome-First for async alignment; ISO 42010 Companion for stakeholders, concerns, views, and traceability.")
	return b.String()
}

func writeTaskPromptRiskCards(b *strings.Builder, cards []taskRiskCard) {
	if len(cards) == 0 {
		return
	}
	fmt.Fprintln(b, "Risk cards:")
	fmt.Fprintln(b, "Treat these as evidence-backed checks, not required edit targets.")
	for _, card := range cards {
		fmt.Fprintf(b, "- %s [%s]: %s\n", card.Title, card.Severity, card.AgentCheck)
		if len(card.Evidence) > 0 {
			fmt.Fprintf(b, "  Evidence: %s\n", strings.Join(firstStrings(card.Evidence, 2), "; "))
		}
	}
	fmt.Fprintln(b)
}

func writeTaskPromptAdvisoryFiles(b *strings.Builder, files []taskAdvisoryFile) {
	if len(files) == 0 {
		return
	}
	fmt.Fprintln(b, "Checkpoint leads:")
	fmt.Fprintln(b, "The current pack is weak, so these prior checkpoint facts are verification leads only. They are not pack-ranked edit targets.")
	for _, file := range files {
		fmt.Fprintf(b, "- `%s` [%s]: %s\n", file.Path, file.Kind, file.AgentCheck)
		if len(file.Evidence) > 0 {
			fmt.Fprintf(b, "  Evidence: %s\n", strings.Join(firstStrings(file.Evidence, 2), "; "))
		}
	}
	fmt.Fprintln(b)
}

func writeTaskPromptPriorSliceEvidence(b *strings.Builder, files []taskAdvisoryFile) {
	if len(files) == 0 {
		return
	}
	fmt.Fprintln(b, "Prior slice evidence:")
	fmt.Fprintln(b, "These facts were checkpointed by earlier targets in this task. Verify them for continuity; they are not permission to widen this slice.")
	for _, file := range files {
		fmt.Fprintf(b, "- `%s` [%s]: %s\n", file.Path, file.Kind, file.AgentCheck)
		if len(file.Evidence) > 0 {
			fmt.Fprintf(b, "  Evidence: %s\n", strings.Join(firstStrings(file.Evidence, 2), "; "))
		}
	}
	fmt.Fprintln(b)
}

func firstNonEmptyTaskString(values ...string) string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			return value
		}
	}
	return ""
}

func taskNextSlice(manifest taskManifest) (taskSliceArtifact, error) {
	if len(manifest.LifecycleConflicts) > 0 {
		conflict := manifest.LifecycleConflicts[0]
		return taskSliceArtifact{}, fmt.Errorf("task target %s has conflicting checkpoint heads (%s); record a resolving checkpoint with repeatable --supersedes", conflict.Target, strings.Join(conflict.HeadCheckpointIDs, ", "))
	}
	slices := taskSyncSlices(manifest)
	for _, slice := range slices {
		if strings.EqualFold(strings.TrimSpace(slice.Stage), "started") && !taskTargetTerminal(slice) {
			return slice, nil
		}
	}
	for _, group := range taskSliceProgressionGroups(manifest) {
		if len(group) == 0 {
			continue
		}
		base := group[0]
		if !taskTargetTerminal(base) {
			return base, nil
		}
		lastTerminal := base
		for _, iteration := range group[1:] {
			if !taskTargetTerminal(iteration) {
				return iteration, nil
			}
			lastTerminal = iteration
		}
		if !taskDecisionAllowsSiblingAdvance(lastTerminal) {
			return taskSliceArtifact{}, taskNextBlockedByDecisionError(manifest, lastTerminal)
		}
	}
	if len(slices) == 0 {
		return taskSliceArtifact{}, fmt.Errorf("task has no slice targets")
	}
	if manifest.Durability.Required && !taskDurabilityReviewComplete(manifest) {
		return taskSeriesCloseoutTarget(manifest), nil
	}
	return taskSliceArtifact{}, fmt.Errorf("all task targets are terminal")
}

func taskSeriesCloseoutTarget(manifest taskManifest) taskSliceArtifact {
	series := defaultTaskSeries(manifest.Series)
	return taskSliceArtifact{
		ID:                   series + "00",
		Title:                "Review durable records and close the task track",
		Plan:                 manifest.Artifacts.Index,
		Result:               manifest.Artifacts.Index,
		Kind:                 "closeout",
		Stage:                manifest.Status,
		Decision:             manifest.Decision,
		UpdatedAt:            manifest.UpdatedAt,
		LatestCheckpointID:   manifest.LatestCheckpointID,
		LatestCheckpoint:     manifest.LatestCheckpoint,
		LatestCheckpointJSON: manifest.LatestCheckpointJSON,
	}
}

func taskDurabilityReviewComplete(manifest taskManifest) bool {
	disposition := strings.ToLower(strings.TrimSpace(manifest.Durability.Disposition))
	if disposition != "none" && disposition != "recorded" && disposition != "deferred" {
		return false
	}
	decision := strings.ToLower(strings.TrimSpace(manifest.Decision))
	return decision == "complete" || decision == "completed"
}

func taskSliceProgressionGroups(manifest taskManifest) [][]taskSliceArtifact {
	slices := taskSyncSlices(manifest)
	byID := make(map[string]taskSliceArtifact, len(slices))
	for _, slice := range slices {
		byID[strings.ToUpper(strings.TrimSpace(slice.ID))] = slice
	}
	childByParent := map[string][]taskSliceArtifact{}
	var groups [][]taskSliceArtifact
	for _, slice := range slices {
		if taskSliceIsIteration(slice) {
			parentID := strings.ToUpper(strings.TrimSpace(firstNonEmptyTaskString(slice.ParentID, taskSliceParentIDFromIteration(slice.ID))))
			childByParent[parentID] = append(childByParent[parentID], slice)
			continue
		}
		groups = append(groups, []taskSliceArtifact{slice})
	}
	for i := range groups {
		parentID := strings.ToUpper(strings.TrimSpace(groups[i][0].ID))
		children := childByParent[parentID]
		sort.SliceStable(children, func(a, b int) bool {
			return taskIterationOrdinal(children[a]) < taskIterationOrdinal(children[b])
		})
		groups[i] = append(groups[i], children...)
		delete(childByParent, parentID)
	}
	var orphanParents []string
	for parentID := range childByParent {
		if _, ok := byID[parentID]; ok {
			continue
		}
		orphanParents = append(orphanParents, parentID)
	}
	sort.Strings(orphanParents)
	for _, parentID := range orphanParents {
		children := childByParent[parentID]
		sort.SliceStable(children, func(a, b int) bool {
			return taskIterationOrdinal(children[a]) < taskIterationOrdinal(children[b])
		})
		groups = append(groups, children)
	}
	return groups
}

func taskSliceIsIteration(slice taskSliceArtifact) bool {
	return strings.TrimSpace(slice.ParentID) != "" || strings.Contains(strings.TrimSpace(slice.ID), "-")
}

func taskSliceParentIDFromIteration(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if before, _, ok := strings.Cut(id, "-"); ok {
		return before
	}
	return ""
}

func taskIterationOrdinal(slice taskSliceArtifact) int {
	id := strings.TrimSpace(slice.ID)
	if _, suffix, ok := strings.Cut(id, "-"); ok {
		if ordinal, parsed := parseTaskOrdinal(suffix); parsed {
			return ordinal
		}
	}
	return 0
}

func taskDecisionAllowsSiblingAdvance(slice taskSliceArtifact) bool {
	decision := strings.ToLower(strings.TrimSpace(slice.Decision))
	switch decision {
	case "promote", "complete", "completed":
		return true
	case "":
		switch strings.ToLower(strings.TrimSpace(slice.Stage)) {
		case "done", "completed":
			return true
		}
	}
	return false
}

func taskNextBlockedByDecisionError(manifest taskManifest, slice taskSliceArtifact) error {
	decision := strings.ToLower(strings.TrimSpace(slice.Decision))
	if decision == "" {
		decision = strings.ToLower(strings.TrimSpace(slice.Stage))
	}
	taskID := strings.TrimSpace(manifest.TaskID)
	if taskID == "" {
		taskID = "task"
	}
	switch decision {
	case "improve", "rework":
		return fmt.Errorf("task target %s ended with %s; add or choose a follow-up slice before advancing, for example `ds task slice add %s \"<title>\" --after %s --reason %s` or `ds apply %s --target %s-1`", slice.ID, decision, taskID, slice.ID, decision, taskID, slice.ID)
	case "rollback", "rolled_back", "block", "blocked":
		return fmt.Errorf("task target %s ended with %s; automatic next is blocked until the gate is resolved, use `ds task checkpoint %s --target %s --decision promote` or choose an explicit target", slice.ID, decision, taskID, slice.ID)
	default:
		return fmt.Errorf("task target %s ended with %s; automatic next is blocked until the gate is resolved or an explicit target is chosen", slice.ID, firstNonEmptyTaskString(decision, "a terminal state"))
	}
}

func taskTargetTerminal(slice taskSliceArtifact) bool {
	decision := strings.ToLower(strings.TrimSpace(slice.Decision))
	if decision != "" && decision != "continue" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(slice.Stage)) {
	case "done", "completed", "blocked", "split", "superseded", "cancelled", "rolled_back":
		return true
	default:
		return false
	}
}

func taskSiblingTargetIDs(manifest taskManifest, targetID string) []string {
	var out []string
	for _, slice := range taskSyncSlices(manifest) {
		if strings.EqualFold(slice.ID, targetID) {
			continue
		}
		out = appendUniqueString(out, slice.ID)
	}
	return out
}

func buildTaskAuditOutput(ctx taskTargetContext, includeCurrentGitDiff bool) (taskAuditOutput, error) {
	observed, checkpoints, err := readTaskObservedPathsForTarget(ctx.Workspace, ctx.Slice.ID)
	if err != nil {
		return taskAuditOutput{}, err
	}
	gitDiffFiles := appendNormalizedUnique(nil, observed.GitDiffFiles...)
	var notes []string
	if includeCurrentGitDiff {
		current := collectTaskGitDiffEvidence(ctx.RepoRoot, 12000)
		gitDiffFiles = appendNormalizedUnique(gitDiffFiles, current.ChangedFiles...)
		if current.Error != "" {
			notes = append(notes, "Current git diff evidence could not be fully collected: "+current.Error)
		}
	}
	allowed := taskAuditAllowedSurface(ctx)
	reviewSurface := taskAuditReviewSurface(ctx)
	observedEdited := appendNormalizedUnique(nil, observed.FilesEdited...)
	observedChanged := appendNormalizedUnique(nil, observedEdited...)
	observedChanged = appendNormalizedUnique(observedChanged, gitDiffFiles...)

	var inScope []string
	var review []string
	var outOfScope []string
	for _, path := range observedChanged {
		switch {
		case containsPath(allowed, path):
			inScope = appendNormalizedUnique(inScope, path)
		case containsPath(reviewSurface, path) || taskAuditPathInWorkspace(ctx, path):
			review = appendNormalizedUnique(review, path)
		default:
			outOfScope = appendNormalizedUnique(outOfScope, path)
		}
	}

	split := classifyTaskAuditOutOfScopePaths(ctx, outOfScope, observed.MissedFiles)
	notes = append(notes, split.Notes...)

	recommendation := "pass"
	switch {
	case len(split.Drift) > 0:
		recommendation = taskAuditVerdictDrift
	case len(split.NewSurface) > 0:
		recommendation = taskAuditVerdictNewSurface
	case len(split.PackMiss) > 0:
		recommendation = taskAuditVerdictPackMiss
	case len(split.Unclassified) > 0 || len(review) > 0:
		recommendation = "review"
	}
	if len(observedChanged) == 0 {
		notes = append(notes, "No edited-file or git-diff evidence found for this target yet.")
		recommendation = "review"
	}
	if len(checkpoints) == 0 {
		notes = append(notes, "No structured checkpoint JSON matched this target.")
	}
	if includeCurrentGitDiff {
		notes = append(notes, "Current git diff files were included in the scope audit.")
	}

	return taskAuditOutput{
		TaskID:          ctx.Manifest.TaskID,
		Series:          defaultTaskSeries(ctx.Manifest.Series),
		Target:          ctx.Slice.ID,
		Title:           ctx.Slice.Title,
		Recommendation:  recommendation,
		ObservedEdited:  observedEdited,
		GitDiffFiles:    gitDiffFiles,
		InScopePaths:    inScope,
		ReviewPaths:     review,
		OutOfScopePaths: outOfScope,
		PackMissPaths:   split.PackMiss,
		NewSurfacePaths: split.NewSurface,
		DriftPaths:      split.Drift,
		Unclassified:    split.Unclassified,
		AllowedSurface:  allowed,
		ReviewSurface:   reviewSurface,
		Checkpoints:     checkpoints,
		Notes:           uniqueStrings(notes),
	}, nil
}

// taskAuditScopeSplit separates out-of-scope paths into the reasons they landed
// there: a pack that failed to predict them, a surface this slice created,
// genuine drift into an unrelated subsystem, or facts we could not establish.
type taskAuditScopeSplit struct {
	PackMiss     []string
	NewSurface   []string
	Drift        []string
	Unclassified []string
	Notes        []string
}

// classifyTaskAuditOutOfScopePaths labels every out-of-scope path, in the order
// that puts the cheapest and strongest pack evidence first:
//
//  1. recorded with --missed-file for this target: pack miss;
//  2. listed in the pack's own noise_risks: pack miss, and the strongest kind,
//     because the pack looked at the file, called it a distraction, and the
//     slice needed it anyway;
//  3. not tracked at HEAD: new surface this slice created;
//  4. tracked at HEAD inside a predicted relevant area: pack miss, because Go
//     packages are directories and the pack named the subsystem but not the file;
//  5. tracked at HEAD but shared surface no subsystem owns, such as a
//     repository-root file or documentation: pack miss, because drift is a claim
//     about code subsystems and these cannot be in one;
//  6. tracked at HEAD outside every relevant area: drift, the one case where the
//     slice reached a source subsystem the pack never identified as relevant.
//
// Neither fallback asserts blame. With no relevant areas recorded there is no
// basis for a drift claim, so a tracked unpredicted path is a pack miss. When
// HEAD tracking cannot be established the paths stay unclassified and the
// verdict falls to review, because calling something drift on facts we could
// not determine is the same error this split exists to remove.
func classifyTaskAuditOutOfScopePaths(ctx taskTargetContext, outOfScope, missedFiles []string) taskAuditScopeSplit {
	var split taskAuditScopeSplit
	if len(outOfScope) == 0 {
		return split
	}
	noiseRisks := predictedFilePaths(ctx.Manifest.Predicted.NoiseRisks)
	var unresolved []string
	for _, path := range outOfScope {
		if containsPath(missedFiles, path) || containsPath(noiseRisks, path) {
			split.PackMiss = appendNormalizedUnique(split.PackMiss, path)
			continue
		}
		unresolved = append(unresolved, normalizeSinglePath(path))
	}
	if len(unresolved) == 0 {
		return split
	}
	tracked, ok := taskAuditTrackedAtHead(ctx.RepoRoot, unresolved)
	if !ok {
		split.Unclassified = appendNormalizedUnique(split.Unclassified, unresolved...)
		split.Notes = append(split.Notes, "Git HEAD tracking could not be determined, so these paths were left unclassified rather than reported as drift.")
		return split
	}
	areas := taskAuditRelevantAreas(ctx)
	for _, path := range unresolved {
		switch {
		case !tracked[path]:
			split.NewSurface = appendNormalizedUnique(split.NewSurface, path)
		case len(areas) == 0 || taskAuditPathInRelevantArea(areas, path):
			split.PackMiss = appendNormalizedUnique(split.PackMiss, path)
		case taskAuditPathIsSharedSurface(path):
			split.PackMiss = appendNormalizedUnique(split.PackMiss, path)
		default:
			split.Drift = appendNormalizedUnique(split.Drift, path)
		}
	}
	return split
}

// taskAuditRelevantAreas returns the subsystems the pack identified as relevant.
func taskAuditRelevantAreas(ctx taskTargetContext) []string {
	var areas []string
	for _, area := range ctx.Manifest.Predicted.RelevantAreas {
		area = strings.Trim(normalizeSinglePath(area), "/")
		if area == "" || area == "." {
			continue
		}
		areas = appendUniqueString(areas, area)
	}
	return areas
}

// taskAuditSharedSurfaceExtensions are the documentation and configuration file
// types that are shared surface rather than a code subsystem.
var taskAuditSharedSurfaceExtensions = map[string]bool{
	".md":   true,
	".rst":  true,
	".txt":  true,
	".adoc": true,
	".yaml": true,
	".yml":  true,
	".json": true,
	".toml": true,
	".ini":  true,
	".cfg":  true,
}

// taskAuditPathIsSharedSurface reports whether a path is shared surface that no
// subsystem owns: a repository-root file, anything under a docs directory, or a
// documentation or configuration file anywhere. Drift is a claim about code
// subsystems, and none of these can be in one, so they cannot drift out of an
// area. The pack has a dedicated docs_plans_config slot; when it predicts
// nothing there and the slice needed documentation anyway, the pack missed.
func taskAuditPathIsSharedSurface(path string) bool {
	path = strings.Trim(normalizeSinglePath(path), "/")
	if path == "" {
		return false
	}
	if !strings.Contains(path, "/") {
		return true
	}
	for _, segment := range strings.Split(path, "/") {
		if strings.EqualFold(segment, "docs") {
			return true
		}
	}
	return taskAuditSharedSurfaceExtensions[strings.ToLower(filepath.Ext(path))]
}

// taskAuditPathInRelevantArea matches a path prefix at a path-segment boundary,
// so "internal/commands" covers "internal/commands/task.go" but never
// "internal/commandsfoo/x.go".
func taskAuditPathInRelevantArea(areas []string, path string) bool {
	path = strings.Trim(normalizeSinglePath(path), "/")
	for _, area := range areas {
		if path == area || strings.HasPrefix(path, area+"/") {
			return true
		}
	}
	return false
}

// taskAuditTrackedAtHead reports which of paths are tracked in the HEAD commit.
// Pathspecs are literal so a recorded path containing a glob character cannot
// match something it does not name. It runs one bounded `git ls-tree` per batch
// of pathspecs, and falls back to a single `git rev-parse` only when that call
// fails, so a repository without commits is told apart from a directory that is
// not a git repository at all.
// The second return value is false when tracking could not be determined.
func taskAuditTrackedAtHead(repoRoot string, paths []string) (map[string]bool, bool) {
	tracked := map[string]bool{}
	const pathspecBatch = 100
	for start := 0; start < len(paths); start += pathspecBatch {
		end := start + pathspecBatch
		if end > len(paths) {
			end = len(paths)
		}
		args := []string{"--literal-pathspecs", "ls-tree", "-r", "-z", "--name-only", "--full-name", "HEAD", "--"}
		args = append(args, paths[start:end]...)
		output, truncated, err := runBoundedGitCommand(repoRoot, taskAuditGitMaxBytes, args...)
		if err != nil {
			return taskAuditEmptyHeadTree(repoRoot)
		}
		if truncated {
			return nil, false
		}
		for _, name := range strings.Split(output, "\x00") {
			name = normalizeSinglePath(name)
			if name == "" {
				continue
			}
			tracked[name] = true
		}
	}
	return tracked, true
}

// taskAuditEmptyHeadTree decides what a failed HEAD listing means: inside a git
// repository it means there is no commit yet, so nothing is tracked; anywhere
// else tracking is simply unknown.
func taskAuditEmptyHeadTree(repoRoot string) (map[string]bool, bool) {
	output, _, err := runBoundedGitCommand(repoRoot, taskAuditGitMaxBytes, "rev-parse", "--is-inside-work-tree")
	if err != nil || !strings.EqualFold(strings.TrimSpace(output), "true") {
		return nil, false
	}
	return map[string]bool{}, true
}

func writeTaskAuditHuman(out io.Writer, audit taskAuditOutput) error {
	fmt.Fprintf(out, "Scope audit: %s %s\n", audit.TaskID, audit.Target)
	fmt.Fprintf(out, "Recommendation: %s\n", audit.Recommendation)
	if len(audit.InScopePaths) > 0 {
		fmt.Fprintln(out, "In scope:")
		for _, path := range audit.InScopePaths {
			fmt.Fprintf(out, "  - %s\n", path)
		}
	}
	if len(audit.ReviewPaths) > 0 {
		fmt.Fprintln(out, "Review:")
		for _, path := range audit.ReviewPaths {
			fmt.Fprintf(out, "  - %s\n", path)
		}
	}
	if len(audit.OutOfScopePaths) > 0 {
		fmt.Fprintln(out, "Out of scope:")
		for _, path := range audit.OutOfScopePaths {
			fmt.Fprintf(out, "  - %s (%s)\n", path, taskAuditPathKindLabel(audit, path))
		}
	}
	if len(audit.PackMissPaths) > 0 {
		fmt.Fprintf(out, "The pack did not predict %d files this slice needed. Record the missing code files with --missed-file so later packs improve. This is not agent drift.\n", len(audit.PackMissPaths))
	}
	if len(audit.NewSurfacePaths) > 0 {
		fmt.Fprintf(out, "This slice created %d files outside the predicted surface; confirm the slice title covers them.\n", len(audit.NewSurfacePaths))
	}
	if len(audit.DriftPaths) > 0 {
		fmt.Fprintf(out, "This slice edited %d source files in subsystems outside every area the pack identified as relevant; confirm the slice should reach them.\n", len(audit.DriftPaths))
	}
	if len(audit.Notes) > 0 {
		fmt.Fprintln(out, "Notes:")
		for _, note := range audit.Notes {
			fmt.Fprintf(out, "  - %s\n", note)
		}
	}
	return nil
}

func taskAuditPathKindLabel(audit taskAuditOutput, path string) string {
	switch {
	case containsPath(audit.PackMissPaths, path):
		return "pack miss"
	case containsPath(audit.NewSurfacePaths, path):
		return "new surface"
	case containsPath(audit.DriftPaths, path):
		return "drift"
	default:
		return "unclassified"
	}
}

func readTaskObservedPathsForTarget(workspace, targetID string) (taskObservedPaths, []string, error) {
	var observed taskObservedPaths
	var checkpoints []string
	checkpointDir := filepath.Join(workspace, "checkpoints")
	entries, err := os.ReadDir(checkpointDir)
	if os.IsNotExist(err) {
		return observed, checkpoints, nil
	}
	if err != nil {
		return observed, checkpoints, fmt.Errorf("read checkpoints: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		path := filepath.Join(checkpointDir, entry.Name())
		record, err := readTaskCheckpointRecord(path)
		if err != nil {
			return observed, checkpoints, err
		}
		if !strings.EqualFold(strings.TrimSpace(record.Slice), targetID) {
			continue
		}
		appendObservedFromCheckpointRecord(&observed, record)
		checkpoints = append(checkpoints, taskRelativePath(workspace, path))
	}
	return observed, checkpoints, nil
}

func taskAuditAllowedSurface(ctx taskTargetContext) []string {
	var allowed []string
	allowed = appendNormalizedUnique(allowed, predictedFilePaths(ctx.Manifest.Predicted.PrimaryFiles)...)
	allowed = appendNormalizedUnique(allowed, predictedFilePaths(ctx.Manifest.Predicted.Tests)...)
	allowed = appendNormalizedUnique(allowed, taskAuditWorkspaceArtifactPaths(ctx)...)
	return allowed
}

func taskAuditReviewSurface(ctx taskTargetContext) []string {
	var review []string
	review = appendNormalizedUnique(review, predictedFilePaths(ctx.Manifest.Predicted.DocsPlansConfig)...)
	review = appendNormalizedUnique(review, predictedFilePaths(ctx.Manifest.Predicted.SupportingContext)...)
	for _, path := range taskAuditWorkspaceArtifactPaths(ctx) {
		review = appendNormalizedUnique(review, path)
	}
	return review
}

func taskAuditWorkspaceArtifactPaths(ctx taskTargetContext) []string {
	var out []string
	workspaceRel := taskRelativePath(ctx.RepoRoot, ctx.Workspace)
	add := func(path string) {
		path = filepath.ToSlash(strings.TrimSpace(path))
		if path == "" {
			return
		}
		out = appendNormalizedUnique(out, path)
		if workspaceRel != "" && workspaceRel != "." {
			out = appendNormalizedUnique(out, filepath.ToSlash(filepath.Join(workspaceRel, filepath.FromSlash(path))))
		}
	}
	add(taskManifestFilename)
	add(ctx.Manifest.Artifacts.Index)
	add(ctx.Slice.Plan)
	add(ctx.Slice.Result)
	return out
}

func taskAuditPathInWorkspace(ctx taskTargetContext, path string) bool {
	path = normalizeSinglePath(path)
	workspaceRel := normalizeSinglePath(taskRelativePath(ctx.RepoRoot, ctx.Workspace))
	if workspaceRel == "" || workspaceRel == "." {
		return false
	}
	return path == workspaceRel || strings.HasPrefix(path, strings.TrimRight(workspaceRel, "/")+"/")
}

func taskSliceArtifacts(series, query string, values []string) []taskSliceArtifact {
	series = defaultTaskSeries(series)
	titles := normalizeTaskSliceTitles(query, values)
	usedSlugs := map[string]int{}
	var out []taskSliceArtifact
	for i, title := range titles {
		out = append(out, taskSliceArtifactWithSlug(fmt.Sprintf("%s%02d", series, i+1), title, uniqueTaskSliceSlug(title, usedSlugs), "slice", "", ""))
	}
	return out
}

func newTaskSliceArtifact(series string, ordinal int, title string, usedSlugs map[string]int) taskSliceArtifact {
	if ordinal <= 0 {
		ordinal = 1
	}
	id := fmt.Sprintf("%s%02d", defaultTaskSeries(series), ordinal)
	return taskSliceArtifactWithSlug(id, title, uniqueTaskSliceSlug(title, usedSlugs), "slice", "", "")
}

func newTaskIterationArtifact(parent taskSliceArtifact, ordinal int, title, reason string, usedSlugs map[string]int) taskSliceArtifact {
	if ordinal <= 0 {
		ordinal = 1
	}
	id := fmt.Sprintf("%s-%d", parent.ID, ordinal)
	budget := taskSliceSlugBudget - (len(id) - len(parent.ID))
	return taskSliceArtifactWithSlug(id, title, uniqueTaskSliceSlugWithBudget(title, usedSlugs, budget), "iteration", parent.ID, reason)
}

func taskSliceArtifactWithSlug(id, title, slug, kind, parentID, reason string) taskSliceArtifact {
	if kind == "" {
		kind = "slice"
	}
	return taskSliceArtifact{
		ID:       id,
		Title:    title,
		Plan:     fmt.Sprintf("%s-%s-plan.md", id, slug),
		Result:   fmt.Sprintf("%s-%s-result.md", id, slug),
		Kind:     kind,
		ParentID: parentID,
		Reason:   reason,
	}
}

func nextTaskSliceOrdinal(manifest taskManifest) int {
	series := defaultTaskSeries(manifest.Series)
	maxOrdinal := 0
	for _, slice := range manifest.Artifacts.Slices {
		if slice.ParentID != "" || strings.Contains(slice.ID, "-") {
			continue
		}
		id := strings.ToUpper(strings.TrimSpace(slice.ID))
		if !strings.HasPrefix(id, series) {
			continue
		}
		ordinal, ok := parseTaskOrdinal(id[len(series):])
		if ok && ordinal > maxOrdinal {
			maxOrdinal = ordinal
		}
	}
	return maxOrdinal + 1
}

func nextTaskIterationOrdinal(manifest taskManifest, parentID string) int {
	prefix := strings.ToUpper(strings.TrimSpace(parentID)) + "-"
	maxOrdinal := 0
	for _, slice := range manifest.Artifacts.Slices {
		id := strings.ToUpper(strings.TrimSpace(slice.ID))
		if !strings.HasPrefix(id, prefix) {
			continue
		}
		ordinal, ok := parseTaskOrdinal(strings.TrimPrefix(id, prefix))
		if ok && ordinal > maxOrdinal {
			maxOrdinal = ordinal
		}
	}
	return maxOrdinal + 1
}

func parseTaskOrdinal(value string) (int, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	ordinal := 0
	for _, r := range value {
		if !unicode.IsDigit(r) {
			return 0, false
		}
		ordinal = ordinal*10 + int(r-'0')
	}
	return ordinal, true
}

func taskUsedSliceSlugs(manifest taskManifest) map[string]int {
	used := map[string]int{}
	for _, slice := range manifest.Artifacts.Slices {
		path := slice.Plan
		if path == "" {
			path = slice.Result
		}
		base := filepath.Base(filepath.ToSlash(path))
		base = strings.TrimSuffix(base, "-plan.md")
		base = strings.TrimSuffix(base, "-result.md")
		parts := strings.SplitN(base, "-", 2)
		if len(parts) != 2 || parts[1] == "" {
			continue
		}
		used[parts[1]]++
	}
	return used
}

func normalizeTaskSliceTitles(query string, values []string) []string {
	var out []string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			out = append(out, value)
		}
	}
	if len(out) == 0 {
		out = append(out, strings.TrimSpace(query))
	}
	return out
}

func uniqueTaskSliceSlug(title string, used map[string]int) string {
	return uniqueTaskSliceSlugWithBudget(title, used, taskSliceSlugBudget)
}

// uniqueTaskSliceSlugWithBudget keeps the de-duplication suffix inside budget
// so the generated file name never exceeds what the budget implies.
func uniqueTaskSliceSlugWithBudget(title string, used map[string]int, budget int) string {
	slug := wordSafeTaskSlug(title, budget)
	seen := used[slug]
	used[slug] = seen + 1
	if seen == 0 {
		return slug
	}
	suffix := fmt.Sprintf("-%d", seen+1)
	remaining := budget - len(suffix)
	if budget > 0 && remaining < 1 {
		remaining = 1
	}
	return wordSafeTaskSlug(title, remaining) + suffix
}

func firstTaskSliceArtifact(paths taskArtifactPaths) taskSliceArtifact {
	if len(paths.Slices) > 0 {
		return paths.Slices[0]
	}
	series := defaultTaskSeries(paths.Series)
	return taskSliceArtifact{
		ID:     series + "01",
		Title:  "First slice",
		Plan:   paths.FirstSlice,
		Result: paths.Result,
	}
}

func taskSeriesIndexFilename(series string) string {
	return fmt.Sprintf("%s00-index.md", defaultTaskSeries(series))
}

func resolveTaskStartSeries(repoRoot, baseDir, taskID, requested string, force bool) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested != "" {
		return normalizeTaskSeries(requested)
	}
	if force {
		manifestPath := filepath.Join(taskWorkspacePath(repoRoot, baseDir, taskID), taskManifestFilename)
		if manifest, err := readTaskManifest(manifestPath); err == nil && strings.TrimSpace(manifest.Series) != "" {
			return normalizeTaskSeries(manifest.Series)
		}
	}
	return nextAvailableTaskSeries(repoRoot, baseDir)
}

func nextAvailableTaskSeries(repoRoot, baseDir string) (string, error) {
	used, err := usedTaskAutoAlphaSeries(repoRoot, baseDir)
	if err != nil {
		return "", err
	}
	series := "A"
	for used[series] {
		series = nextTaskAlphaSeries(series)
	}
	return series, nil
}

func usedTaskAutoAlphaSeries(repoRoot, baseDir string) (map[string]bool, error) {
	used := map[string]bool{}
	for _, parent := range taskWorkspaceSearchParents(repoRoot, baseDir) {
		entries, err := os.ReadDir(parent)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("read task workspaces for series discovery: %w", err)
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			manifest, err := readTaskManifest(filepath.Join(parent, entry.Name(), taskManifestFilename))
			if err != nil {
				continue
			}
			series := strings.ToUpper(strings.TrimSpace(manifest.Series))
			if isTaskAutoAlphaSeries(series) {
				used[series] = true
			}
		}
	}
	return used, nil
}

func isTaskAutoAlphaSeries(series string) bool {
	if series == "" {
		return false
	}
	for _, r := range series {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

func nextTaskAlphaSeries(series string) string {
	series = strings.ToUpper(strings.TrimSpace(series))
	if series == "" {
		return "A"
	}
	letters := []byte(series)
	for i := len(letters) - 1; i >= 0; i-- {
		if letters[i] < 'A' || letters[i] > 'Z' {
			return "A"
		}
		if letters[i] == 'Z' {
			letters[i] = 'A'
			continue
		}
		letters[i]++
		return string(letters)
	}
	return strings.Repeat("A", len(letters)+1)
}

func defaultTaskSeries(series string) string {
	series = strings.ToUpper(strings.TrimSpace(series))
	if series == "" {
		return "A"
	}
	return series
}

func taskStartSliceOutputs(workspace string, slices []taskSliceArtifact) []taskStartSliceOutput {
	var out []taskStartSliceOutput
	for _, slice := range slices {
		out = append(out, taskStartSliceOutput{
			ID:         slice.ID,
			Title:      slice.Title,
			PlanPath:   filepath.Join(workspace, slice.Plan),
			ResultPath: filepath.Join(workspace, slice.Result),
		})
	}
	return out
}

func taskCheckpointResourcePaths(manifest taskManifest, slice taskSliceArtifact) []string {
	if slice.ID == "" && slice.Plan == "" && slice.Result == "" {
		slice = firstTaskSliceArtifact(manifest.Artifacts)
	}
	index := manifest.Artifacts.Index
	if index == "" {
		index = taskSeriesIndexFilename(manifest.Series)
	}
	resources := []string{"../" + filepath.ToSlash(index)}
	if slice.Plan != "" {
		resources = append(resources, "../"+filepath.ToSlash(slice.Plan))
	}
	if slice.Result != "" {
		resources = append(resources, "../"+filepath.ToSlash(slice.Result))
	}
	resources = append(resources, "../"+taskManifestFilename)
	return resources
}

func taskSliceForCheckpoint(manifest taskManifest, selector string) (taskSliceArtifact, error) {
	selector = strings.TrimSpace(selector)
	first := firstTaskSliceArtifact(manifest.Artifacts)
	if selector == "" {
		return first, nil
	}
	if isTaskSeriesTarget(manifest, selector) {
		return taskSeriesCloseoutTarget(manifest), nil
	}
	for _, slice := range manifest.Artifacts.Slices {
		if taskSliceMatchesSelector(slice, selector) {
			return slice, nil
		}
	}
	if taskSliceMatchesSelector(first, selector) {
		return first, nil
	}
	var available []string
	for _, slice := range manifest.Artifacts.Slices {
		label := slice.ID
		if slice.Title != "" {
			label += " (" + slice.Title + ")"
		}
		available = append(available, label)
	}
	if len(available) == 0 && first.ID != "" {
		available = append(available, first.ID)
	}
	if len(available) == 0 {
		return taskSliceArtifact{}, fmt.Errorf("task has no slice artifacts")
	}
	return taskSliceArtifact{}, fmt.Errorf("unknown task slice %q; available: %s", selector, strings.Join(available, ", "))
}

func taskSliceMatchesSelector(slice taskSliceArtifact, selector string) bool {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return false
	}
	for _, candidate := range []string{
		slice.ID,
		slice.Title,
		slice.Plan,
		slice.Result,
		sanitizeTaskFilename(slice.Title),
		taskSliceRecordedSlug(slice),
	} {
		if strings.EqualFold(strings.TrimSpace(candidate), selector) {
			return true
		}
	}
	return false
}

// taskSliceRecordedSlug recovers the slug a slice actually carries in its
// generated file names, so a caller can select the slice by the slug it can
// see on disk. It strips the record's own ID prefix and the known artifact
// suffix rather than splitting on the first hyphen, which would mangle a
// follow-up ID such as "B01-1". Returns "" when no slug can be recovered;
// callers treat that as no additional candidate.
func taskSliceRecordedSlug(slice taskSliceArtifact) string {
	id := strings.TrimSpace(slice.ID)
	if id == "" {
		return ""
	}
	prefix := id + "-"
	for _, candidate := range [][2]string{
		{slice.Plan, "-plan.md"},
		{slice.Result, "-result.md"},
	} {
		path := strings.TrimSpace(candidate[0])
		if path == "" {
			continue
		}
		stem := filepath.Base(filepath.ToSlash(path))
		if !strings.HasSuffix(stem, candidate[1]) {
			continue
		}
		stem = strings.TrimSuffix(stem, candidate[1])
		if len(stem) <= len(prefix) || !strings.EqualFold(stem[:len(prefix)], prefix) {
			continue
		}
		if slug := strings.Trim(stem[len(prefix):], "-"); slug != "" {
			return slug
		}
	}
	return ""
}

type taskPreflight struct {
	Predicted         taskPredictedContext
	AdvisoryFiles     []taskAdvisoryFile
	FreshnessWarnings []taskFreshnessWarning
	RiskCards         []taskRiskCard
	Confidence        taskConfidence
}

func buildTaskPreflight(cmd *cobra.Command, repoRoot, query string, noRefresh bool) (taskPreflight, error) {
	db, err := openDB()
	if err != nil {
		return taskPreflight{}, err
	}
	defer db.Close()

	if !noRefresh {
		if err := ensureRepoIndexedForTask(cmd, db, repoRoot); err != nil {
			return taskPreflight{}, err
		}
	}
	fp := store.FilterParams{RepoRoot: repoRoot}
	loadResult, err := loadRetrievalCandidatesForQueryWithReport(db, fp, query)
	if err != nil {
		return taskPreflight{}, fmt.Errorf("task preflight: %w", err)
	}
	baseCandidates := filterTaskPreflightCandidates(loadResult.Candidates)
	packScoutMode := taskPackScoutMode()
	if packScoutMode == "" {
		return taskPreflight{}, fmt.Errorf("unknown task pack scout mode")
	}
	sourcePackMode := taskSourcePackMode()
	sourcePackConfigured := strings.TrimSpace(taskSourcePackModeEnv()) != ""
	packPresentationMode := taskPackPresentationMode()
	packPresentationConfigured := strings.TrimSpace(taskPackPresentationModeEnv()) != ""
	scoutPreset := findPackScoutPresetOptions{
		SourcePackMode:             sourcePackMode,
		SourcePackConfigured:       sourcePackConfigured,
		PackPresentationMode:       packPresentationMode,
		PackPresentationConfigured: packPresentationConfigured,
	}
	applyFindPackScoutPreset(packScoutMode, &scoutPreset)
	sourcePackMode = normalizeFindSourcePackMode(scoutPreset.SourcePackMode)
	if sourcePackMode == "" {
		return taskPreflight{}, fmt.Errorf("unknown task source pack mode")
	}
	packPresentationMode = normalizeFindPackPresentationMode(scoutPreset.PackPresentationMode)
	if packPresentationMode == "" {
		return taskPreflight{}, fmt.Errorf("unknown task pack presentation mode")
	}
	sourceManifestMode := indexquery.SourceManifestCandidateModeOff
	sourceManifestConsumption := false
	switch sourcePackMode {
	case findSourcePackModeCompactManifestV0, findSourcePackModeCompactManifestV1, findSourcePackModeCompactManifestV2:
		sourceManifestMode = indexquery.SourceManifestCandidateModeWindow
		sourceManifestConsumption = true
	}
	candidates := append([]retrieval.Candidate(nil), baseCandidates...)
	if sourceManifestMode != indexquery.SourceManifestCandidateModeOff {
		manifestCandidates, _, err := loadFindSourceManifestCandidates(db, fp, query, sourceManifestMode)
		if err != nil {
			return taskPreflight{}, fmt.Errorf("task source manifest candidates: %w", err)
		}
		candidates = append(candidates, filterTaskPreflightCandidates(manifestCandidates)...)
	}
	retriever := retrieval.WeightedFilesRetrieverV0{
		AnchorFirstRanking: true,
		AnchorFirstMode:    retrieval.DefaultAnchorFirstMode,
	}
	var baselineMatches []retrieval.Candidate
	if sourcePackMode == findSourcePackModeCompactManifestV2 {
		baselineMatches = retrieveFindMatches(retriever, baseCandidates, query)
	}
	matches := retrieveFindMatches(retriever, candidates, query)
	if sourceManifestConsumption && sourceManifestMode != indexquery.SourceManifestCandidateModeOff {
		if sourcePackMode == findSourcePackModeCompactManifestV2 {
			if len(baselineMatches) > 0 {
				baselineMatches = addFindPackCompanionCandidates(cmd.Context(), fp.RepoRoot, query, baselineMatches, baseCandidates, taskPackCompanionMode())
			}
			matches = applyFindSourceManifestConsumptionV2Scout(db, fp, query, baselineMatches, matches, candidates)
		} else if sourcePackMode == findSourcePackModeCompactManifestV1 {
			matches = applyFindSourceManifestConsumptionV1Scout(db, fp, query, matches, candidates)
		} else {
			matches = applyFindSourceManifestConsumptionScout(query, matches, candidates)
		}
	}
	if packScoutMode == findPackScoutModeBetaV0 {
		matches = retrieval.AddScoutAnchorAdmissionCandidates(matches, baseCandidates, query)
	}
	packResult, err := buildFindPackAssemblyFromMatches(cmd.Context(), db, fp, query, matches, candidates, findPackAssemblyOptions{
		PackCompanions:       taskPackCompanionMode(),
		SourceTestReceipts:   findSourceTestReceiptsModeOff,
		GitReceipts:          true,
		PackPresentationMode: packPresentationMode,
		PackScoutMode:        packScoutMode,
	})
	if err != nil {
		return taskPreflight{}, fmt.Errorf("task preflight pack assembly: %w", err)
	}
	predicted := predictedContextFromPack(packResult.RolePack, packResult.GitTrust)
	predicted.RelevantAreas = relevantAreasFromPredicted(predicted)
	freshnessWarnings := taskFreshnessWarnings(repoRoot, query, candidates)
	confidence := confidenceForPredicted(predicted)
	facts := recentTaskCheckpointFacts(db, repoRoot, taskRiskFactLimit)
	riskCards := buildTaskRiskCardsFromFacts(query, predicted, freshnessWarnings, facts)
	advisoryFiles := taskAdvisoryFilesFromCheckpointFacts(query, predicted, facts)
	return taskPreflight{Predicted: predicted, AdvisoryFiles: advisoryFiles, FreshnessWarnings: freshnessWarnings, RiskCards: riskCards, Confidence: confidence}, nil
}

func taskPackCompanionMode() string {
	if value := strings.TrimSpace(os.Getenv("DEVSPECS_TASK_PACK_COMPANION_MODE")); value != "" {
		return value
	}
	if value := strings.TrimSpace(os.Getenv("DEVSPECS_PACK_COMPANION_MODE")); value != "" {
		return value
	}
	return findPackCompanionModeAll
}

func taskPackScoutMode() string {
	envValue := strings.TrimSpace(os.Getenv("DEVSPECS_TASK_PACK_SCOUT_MODE"))
	if envValue == "" {
		envValue = strings.TrimSpace(os.Getenv("DEVSPECS_PACK_SCOUT_MODE"))
	}
	return resolveFindPackScoutMode("", true, false, envValue)
}

func taskSourcePackModeEnv() string {
	if value := strings.TrimSpace(os.Getenv("DEVSPECS_TASK_EXPERIMENTAL_SOURCE_PACK_MODE")); value != "" {
		return value
	}
	return strings.TrimSpace(os.Getenv("DEVSPECS_EXPERIMENTAL_SOURCE_PACK_MODE"))
}

func taskSourcePackMode() string {
	if value := taskSourcePackModeEnv(); value != "" {
		return value
	}
	return findSourcePackModeOff
}

func taskPackPresentationModeEnv() string {
	if value := strings.TrimSpace(os.Getenv("DEVSPECS_TASK_PACK_PRESENTATION_MODE")); value != "" {
		return value
	}
	return strings.TrimSpace(os.Getenv("DEVSPECS_PACK_PRESENTATION_MODE"))
}

func taskPackPresentationMode() string {
	if value := taskPackPresentationModeEnv(); value != "" {
		return value
	}
	return findPackPresentationModeOff
}

func filterTaskPreflightCandidates(candidates []retrieval.Candidate) []retrieval.Candidate {
	if len(candidates) == 0 {
		return nil
	}
	out := make([]retrieval.Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		if taskWorkspaceContextPath(candidate.Path) {
			continue
		}
		out = append(out, candidate)
	}
	return out
}

func taskWorkspaceContextPath(path string) bool {
	path = normalizeSinglePath(path)
	if path == "" {
		return false
	}
	path = strings.TrimPrefix(path, "./")
	path = strings.ToLower(strings.Trim(filepath.ToSlash(path), "/"))
	return taskGeneratedWorkspaceRelPath(path) ||
		strings.Contains(path, "/.devspecs/tasks/") ||
		strings.Contains(path, "/devspecs/tasks/")
}

const (
	taskRiskCardLimit      = 6
	taskRiskEvidenceLimit  = 4
	taskRiskFactLimit      = 50
	taskAdvisoryFileLimit  = 5
	taskPriorEvidenceLimit = 8
)

func buildTaskRiskCardsFromFacts(query string, predicted taskPredictedContext, warnings []taskFreshnessWarning, facts []store.TaskCheckpointFact) []taskRiskCard {
	var cards []taskRiskCard
	if len(warnings) > 0 {
		var evidence []string
		for _, warning := range warnings {
			if warning.Path == "" {
				continue
			}
			item := "`" + warning.Path + "`"
			if warning.Reason != "" {
				item += " - " + warning.Reason
			}
			evidence = appendUniqueString(evidence, item)
		}
		cards = appendTaskRiskCard(cards, taskRiskCard{
			ID:         "stale-index",
			Title:      "On-disk paths matched the task but were not indexed",
			Severity:   "medium",
			Source:     "freshness",
			Evidence:   firstStrings(evidence, taskRiskEvidenceLimit),
			AgentCheck: "Inspect the warned files or refresh the index before trusting missing context.",
			Count:      len(evidence),
		})
	}
	cards = append(cards, taskRiskCardsFromCheckpointFacts(query, predicted, facts)...)
	if len(cards) > taskRiskCardLimit {
		return cards[:taskRiskCardLimit]
	}
	return cards
}

func taskAdvisoryFilesFromCheckpointFacts(query string, predicted taskPredictedContext, facts []store.TaskCheckpointFact) []taskAdvisoryFile {
	queryTerms := taskFreshnessQueryTerms(query)
	predictedWeak := taskAdvisoryPredictedContextWeak(predicted)
	var out []taskAdvisoryFile
	if !predictedWeak {
		return nil
	}
	for _, fact := range facts {
		feedback := parseTaskCheckpointFeedbackJSON(fact.FeedbackJSON)
		learnings := parseTaskCheckpointLearningsJSON(fact.LearningsJSON)
		actual := parseTaskCheckpointActualContextJSON(fact.ActualContextJSON)
		queryMatchedFact := taskRiskFactMatchesQuery(queryTerms, feedback, learnings)
		relatedToPredicted := taskCheckpointFactRelatedToPredicted(actual, feedback, learnings, predicted)
		if !queryMatchedFact && !relatedToPredicted {
			continue
		}
		for _, path := range appendNormalizedUnique(nil, actual.FilesRead...) {
			out = appendTaskAdvisoryFile(out, taskAdvisoryFile{
				Path:       path,
				Kind:       taskAdvisoryActualKind(path, false),
				Source:     "checkpoint_fact",
				Evidence:   []string{taskRiskFactPathEvidence(fact, "read", path)},
				AgentCheck: taskAdvisoryAgentCheck(taskAdvisoryActualKind(path, false)),
			})
		}
		for _, path := range appendNormalizedUnique(nil, actual.FilesEdited...) {
			out = appendTaskAdvisoryFile(out, taskAdvisoryFile{
				Path:       path,
				Kind:       taskAdvisoryActualKind(path, true),
				Source:     "checkpoint_fact",
				Evidence:   []string{taskRiskFactPathEvidence(fact, "edited", path)},
				AgentCheck: taskAdvisoryAgentCheck(taskAdvisoryActualKind(path, true)),
			})
		}
		for _, path := range appendNormalizedUnique(nil, actual.TestsRead...) {
			out = appendTaskAdvisoryFile(out, taskAdvisoryFile{
				Path:       path,
				Kind:       "prior-test",
				Source:     "checkpoint_fact",
				Evidence:   []string{taskRiskFactPathEvidence(fact, "read test", path)},
				AgentCheck: taskAdvisoryAgentCheck("prior-test"),
			})
		}
		for _, path := range feedback.CriticalMissed {
			kind := "prior-missed-file"
			if looksLikeTestPath(path) {
				kind = "prior-missed-test"
			}
			out = appendTaskAdvisoryFile(out, taskAdvisoryFile{
				Path:       path,
				Kind:       kind,
				Source:     "checkpoint_fact",
				Evidence:   []string{taskRiskFactPathEvidence(fact, "missed", path)},
				AgentCheck: taskAdvisoryAgentCheck(kind),
			})
		}
		for _, path := range feedback.DistractingIncluded {
			out = appendTaskAdvisoryFile(out, taskAdvisoryFile{
				Path:       path,
				Kind:       "prior-noise",
				Source:     "checkpoint_fact",
				Evidence:   []string{taskRiskFactPathEvidence(fact, "called distracting", path)},
				AgentCheck: taskAdvisoryAgentCheck("prior-noise"),
			})
		}
		for _, learning := range learnings {
			if !queryMatchedFact && !taskRiskLearningMatchesPredicted(learning, predicted) {
				continue
			}
			for _, path := range learning.EvidenceRefs {
				kind := "prior-evidence"
				if looksLikeTestPath(path) {
					kind = "prior-test-evidence"
				}
				out = appendTaskAdvisoryFile(out, taskAdvisoryFile{
					Path:       path,
					Kind:       kind,
					Source:     "checkpoint_fact",
					Evidence:   []string{taskRiskFactLearningEvidence(fact, learning)},
					AgentCheck: taskAdvisoryAgentCheck(kind),
				})
			}
		}
	}
	return selectTaskAdvisoryFiles(out)
}

func recentTaskCheckpointFacts(db *store.DB, repoRoot string, limit int) []store.TaskCheckpointFact {
	if db == nil || strings.TrimSpace(repoRoot) == "" {
		return nil
	}
	meta := db.GetRepoByRoot(repoRoot)
	if meta == nil {
		return nil
	}
	facts, err := db.ListRecentTaskCheckpointFacts(meta.ID, limit)
	if err != nil {
		return nil
	}
	return facts
}

func taskCheckpointFactsForTask(repoRoot, taskID string) []store.TaskCheckpointFact {
	repoRoot = strings.TrimSpace(repoRoot)
	taskID = strings.TrimSpace(taskID)
	if repoRoot == "" || taskID == "" {
		return nil
	}
	db, err := openDB()
	if err != nil {
		return nil
	}
	defer db.Close()
	meta := db.GetRepoByRoot(repoRoot)
	if meta == nil {
		return nil
	}
	facts, err := db.ListTaskCheckpointFacts(meta.ID, taskID)
	if err != nil {
		return nil
	}
	return facts
}

func taskPriorSliceEvidenceForPrompt(repoRoot, taskID, target string) []taskAdvisoryFile {
	return taskPriorSliceEvidenceFromFacts(target, taskCheckpointFactsForTask(repoRoot, taskID))
}

func taskPriorSliceEvidenceFromFacts(target string, facts []store.TaskCheckpointFact) []taskAdvisoryFile {
	target = strings.TrimSpace(target)
	var files []taskAdvisoryFile
	for _, fact := range facts {
		if target != "" && strings.EqualFold(strings.TrimSpace(fact.Target), target) {
			continue
		}
		actual := parseTaskCheckpointActualContextJSON(fact.ActualContextJSON)
		feedback := parseTaskCheckpointFeedbackJSON(fact.FeedbackJSON)
		learnings := parseTaskCheckpointLearningsJSON(fact.LearningsJSON)
		for _, path := range appendNormalizedUnique(nil, actual.FilesRead...) {
			files = appendTaskPriorSliceEvidence(files, fact, path, taskAdvisoryActualKind(path, false), "read")
		}
		for _, path := range appendNormalizedUnique(nil, actual.FilesEdited...) {
			files = appendTaskPriorSliceEvidence(files, fact, path, taskAdvisoryActualKind(path, true), "edited")
		}
		for _, path := range appendNormalizedUnique(nil, actual.TestsRead...) {
			files = appendTaskPriorSliceEvidence(files, fact, path, "prior-test", "read test")
		}
		for _, path := range appendNormalizedUnique(nil, feedback.CriticalMissed...) {
			kind := "prior-missed-file"
			if looksLikeTestPath(path) {
				kind = "prior-missed-test"
			}
			files = appendTaskPriorSliceEvidence(files, fact, path, kind, "missed")
		}
		for _, path := range appendNormalizedUnique(nil, feedback.DistractingIncluded...) {
			files = appendTaskPriorSliceEvidence(files, fact, path, "prior-noise", "called distracting")
		}
		for _, learning := range learnings {
			for _, path := range appendNormalizedUnique(nil, learning.EvidenceRefs...) {
				kind := "prior-evidence"
				if looksLikeTestPath(path) {
					kind = "prior-test-evidence"
				}
				if taskWorkspaceContextPath(path) {
					continue
				}
				files = appendTaskAdvisoryFile(files, taskAdvisoryFile{
					Path:       path,
					Kind:       kind,
					Source:     "checkpoint_fact",
					Evidence:   []string{taskRiskFactLearningEvidence(fact, learning)},
					AgentCheck: taskAdvisoryAgentCheck(kind),
				})
			}
		}
	}
	return selectTaskPriorSliceEvidence(files)
}

func appendTaskPriorSliceEvidence(files []taskAdvisoryFile, fact store.TaskCheckpointFact, path, kind, verb string) []taskAdvisoryFile {
	if taskWorkspaceContextPath(path) {
		return files
	}
	return appendTaskAdvisoryFile(files, taskAdvisoryFile{
		Path:       path,
		Kind:       kind,
		Source:     "checkpoint_fact",
		Evidence:   []string{taskRiskFactPathEvidence(fact, verb, path)},
		AgentCheck: taskAdvisoryAgentCheck(kind),
	})
}

func selectTaskPriorSliceEvidence(files []taskAdvisoryFile) []taskAdvisoryFile {
	if len(files) == 0 {
		return nil
	}
	type bucket struct {
		kinds []string
		limit int
	}
	buckets := []bucket{
		{kinds: []string{"prior-source", "prior-edited-source"}, limit: 2},
		{kinds: []string{"prior-test", "prior-missed-test", "prior-test-evidence"}, limit: 4},
		{kinds: []string{"prior-missed-file", "prior-evidence"}, limit: 1},
		{kinds: []string{"prior-noise"}, limit: 1},
	}
	selected := make([]taskAdvisoryFile, 0, len(files))
	usedPaths := map[string]bool{}
	for _, bucket := range buckets {
		count := 0
		for _, kind := range bucket.kinds {
			for _, file := range files {
				path := normalizeSinglePath(file.Path)
				if path == "" || usedPaths[path] || file.Kind != kind {
					continue
				}
				selected = append(selected, file)
				usedPaths[path] = true
				count++
				if count >= bucket.limit || len(selected) >= taskPriorEvidenceLimit {
					break
				}
			}
			if count >= bucket.limit || len(selected) >= taskPriorEvidenceLimit {
				break
			}
		}
		if len(selected) >= taskPriorEvidenceLimit {
			return selected
		}
	}
	for _, file := range files {
		path := normalizeSinglePath(file.Path)
		if path == "" || usedPaths[path] {
			continue
		}
		selected = append(selected, file)
		usedPaths[path] = true
		if len(selected) >= taskPriorEvidenceLimit {
			break
		}
	}
	return selected
}

func taskRiskCardsFromCheckpointFacts(query string, predicted taskPredictedContext, facts []store.TaskCheckpointFact) []taskRiskCard {
	var testMissEvidence []string
	var criticalMissEvidence []string
	var noiseEvidence []string
	var validationEvidence []string
	queryTerms := taskFreshnessQueryTerms(query)
	predictedWeak := taskRiskPredictedContextWeak(predicted)
	for _, fact := range facts {
		feedback := parseTaskCheckpointFeedbackJSON(fact.FeedbackJSON)
		learnings := parseTaskCheckpointLearningsJSON(fact.LearningsJSON)
		queryMatchedFact := predictedWeak && taskRiskFactMatchesQuery(queryTerms, feedback, learnings)
		for _, path := range feedback.CriticalMissed {
			if !taskRiskPathMatchesPredicted(path, predicted) && !queryMatchedFact {
				continue
			}
			evidence := taskRiskFactPathEvidence(fact, "missed", path)
			if looksLikeTestPath(path) {
				testMissEvidence = appendUniqueString(testMissEvidence, evidence)
			} else {
				criticalMissEvidence = appendUniqueString(criticalMissEvidence, evidence)
			}
		}
		for _, path := range feedback.DistractingIncluded {
			if path == "" {
				continue
			}
			noiseEvidence = appendUniqueString(noiseEvidence, taskRiskFactPathEvidence(fact, "called distracting", path))
		}
		for _, learning := range learnings {
			switch strings.ToLower(strings.TrimSpace(learning.LearningType)) {
			case "validation_gap":
				validationEvidence = appendUniqueString(validationEvidence, taskRiskFactLearningEvidence(fact, learning))
			case "noise", "risk_false_positive":
				noiseEvidence = appendUniqueString(noiseEvidence, taskRiskFactLearningEvidence(fact, learning))
			case "miss", "substrate_gap":
				if taskRiskLearningMatchesPredicted(learning, predicted) || (predictedWeak && taskRiskLearningMatchesQuery(queryTerms, learning)) {
					criticalMissEvidence = appendUniqueString(criticalMissEvidence, taskRiskFactLearningEvidence(fact, learning))
				}
			}
		}
	}
	var cards []taskRiskCard
	if len(testMissEvidence) > 0 {
		cards = appendTaskRiskCard(cards, taskRiskCard{
			ID:         "prior-test-miss",
			Title:      "Prior checkpoint missed a related test",
			Severity:   "medium",
			Source:     "checkpoint_fact",
			Evidence:   firstStrings(testMissEvidence, taskRiskEvidenceLimit),
			AgentCheck: "Search same-package and same-stem tests before editing.",
			Count:      len(testMissEvidence),
		})
	}
	if len(criticalMissEvidence) > 0 {
		cards = appendTaskRiskCard(cards, taskRiskCard{
			ID:         "prior-critical-miss",
			Title:      "Prior checkpoint recorded a critical miss in a related area",
			Severity:   "medium",
			Source:     "checkpoint_fact",
			Evidence:   firstStrings(criticalMissEvidence, taskRiskEvidenceLimit),
			AgentCheck: "Inspect the related area before assuming the initial pack is complete.",
			Count:      len(criticalMissEvidence),
		})
	}
	if len(noiseEvidence) > 0 {
		cards = appendTaskRiskCard(cards, taskRiskCard{
			ID:         "prior-noise",
			Title:      "Prior checkpoint recorded distracting context",
			Severity:   "low",
			Source:     "checkpoint_fact",
			Evidence:   firstStrings(noiseEvidence, taskRiskEvidenceLimit),
			AgentCheck: "Keep that family as reference-only unless this task verifies it.",
			Count:      len(noiseEvidence),
		})
	}
	if len(validationEvidence) > 0 {
		cards = appendTaskRiskCard(cards, taskRiskCard{
			ID:         "validation-gap",
			Title:      "Prior checkpoint recorded a validation gap",
			Severity:   "medium",
			Source:     "checkpoint_fact",
			Evidence:   firstStrings(validationEvidence, taskRiskEvidenceLimit),
			AgentCheck: "Identify the first validation command or eval artifact before implementation scope expands.",
			Count:      len(validationEvidence),
		})
	}
	return cards
}

func appendTaskRiskCard(cards []taskRiskCard, card taskRiskCard) []taskRiskCard {
	if strings.TrimSpace(card.ID) == "" || strings.TrimSpace(card.Title) == "" {
		return cards
	}
	for _, existing := range cards {
		if strings.EqualFold(existing.ID, card.ID) {
			return cards
		}
	}
	return append(cards, card)
}

func parseTaskCheckpointFeedbackJSON(text string) taskPredictedContextFeedback {
	var feedback taskPredictedContextFeedback
	_ = json.Unmarshal([]byte(strings.TrimSpace(text)), &feedback)
	return feedback
}

func parseTaskCheckpointActualContextJSON(text string) taskCheckpointActualContext {
	var actual taskCheckpointActualContext
	_ = json.Unmarshal([]byte(strings.TrimSpace(text)), &actual)
	return actual
}

func parseTaskCheckpointLearningsJSON(text string) []taskCheckpointLearning {
	var learnings []taskCheckpointLearning
	_ = json.Unmarshal([]byte(strings.TrimSpace(text)), &learnings)
	return learnings
}

func taskCheckpointFactRelatedToPredicted(actual taskCheckpointActualContext, feedback taskPredictedContextFeedback, learnings []taskCheckpointLearning, predicted taskPredictedContext) bool {
	for _, path := range appendNormalizedUnique(nil, actual.FilesRead...) {
		if taskRiskPathMatchesPredicted(path, predicted) {
			return true
		}
	}
	for _, path := range appendNormalizedUnique(nil, actual.FilesEdited...) {
		if taskRiskPathMatchesPredicted(path, predicted) {
			return true
		}
	}
	for _, path := range appendNormalizedUnique(nil, actual.TestsRead...) {
		if taskRiskPathMatchesPredicted(path, predicted) {
			return true
		}
	}
	for _, path := range feedback.CriticalMissed {
		if taskRiskPathMatchesPredicted(path, predicted) {
			return true
		}
	}
	for _, learning := range learnings {
		if taskRiskLearningMatchesPredicted(learning, predicted) {
			return true
		}
	}
	return false
}

func appendTaskAdvisoryFile(files []taskAdvisoryFile, file taskAdvisoryFile) []taskAdvisoryFile {
	file.Path = normalizeSinglePath(file.Path)
	file.Kind = strings.TrimSpace(file.Kind)
	file.Source = strings.TrimSpace(file.Source)
	file.AgentCheck = strings.TrimSpace(file.AgentCheck)
	if file.Path == "" || file.Kind == "" {
		return files
	}
	if file.Source == "" {
		file.Source = "checkpoint_fact"
	}
	if file.AgentCheck == "" {
		file.AgentCheck = taskAdvisoryAgentCheck(file.Kind)
	}
	for i, existing := range files {
		if containsPath([]string{existing.Path}, file.Path) {
			files[i].Evidence = appendUniqueValues(files[i].Evidence, file.Evidence...)
			if files[i].AgentCheck == "" {
				files[i].AgentCheck = file.AgentCheck
			}
			return files
		}
	}
	return append(files, file)
}

func selectTaskAdvisoryFiles(files []taskAdvisoryFile) []taskAdvisoryFile {
	if len(files) == 0 {
		return nil
	}
	type bucket struct {
		name  string
		kinds []string
		limit int
	}
	buckets := []bucket{
		{name: "source", kinds: []string{"prior-source", "prior-edited-source"}, limit: 1},
		{name: "test", kinds: []string{"prior-missed-test", "prior-test", "prior-test-evidence"}, limit: 1},
		{name: "noise", kinds: []string{"prior-noise"}, limit: 1},
		{name: "miss", kinds: []string{"prior-missed-file"}, limit: 1},
		{name: "evidence", kinds: []string{"prior-test-evidence", "prior-evidence"}, limit: 1},
	}
	selected := make([]taskAdvisoryFile, 0, len(files))
	usedPaths := map[string]bool{}
	for _, bucket := range buckets {
		count := 0
		for _, kind := range bucket.kinds {
			for _, file := range files {
				path := normalizeSinglePath(file.Path)
				if path == "" || usedPaths[path] || file.Kind != kind {
					continue
				}
				selected = append(selected, file)
				usedPaths[path] = true
				count++
				if count >= bucket.limit || len(selected) >= taskAdvisoryFileLimit {
					break
				}
			}
			if count >= bucket.limit || len(selected) >= taskAdvisoryFileLimit {
				break
			}
		}
		if len(selected) >= taskAdvisoryFileLimit {
			return selected
		}
	}
	for _, file := range files {
		path := normalizeSinglePath(file.Path)
		if path == "" || usedPaths[path] {
			continue
		}
		selected = append(selected, file)
		usedPaths[path] = true
		if len(selected) >= taskAdvisoryFileLimit {
			break
		}
	}
	return selected
}

func taskAdvisoryPredictedContextWeak(predicted taskPredictedContext) bool {
	return len(predicted.PrimaryFiles) == 0 || len(predicted.Tests) == 0 || len(taskRiskPredictedPaths(predicted)) == 0
}

func taskAdvisoryActualKind(path string, edited bool) string {
	if looksLikeTestPath(path) {
		return "prior-test"
	}
	if edited {
		return "prior-edited-source"
	}
	return "prior-source"
}

func taskAdvisoryAgentCheck(kind string) string {
	switch strings.TrimSpace(kind) {
	case "prior-source", "prior-edited-source":
		return "Verify this prior source lead before choosing an edit target."
	case "prior-test", "prior-test-evidence":
		return "Verify this prior test lead before editing."
	case "prior-missed-test":
		return "Verify this prior missed test or companion test before editing."
	case "prior-missed-file":
		return "Verify this prior missed file before trusting the initial context."
	case "prior-noise":
		return "Treat as possible noise or reference-only context unless this task verifies it."
	default:
		return "Verify this prior checkpoint evidence before trusting the initial context."
	}
}

func taskRiskPathMatchesPredicted(path string, predicted taskPredictedContext) bool {
	path = normalizeSinglePath(path)
	if path == "" {
		return false
	}
	for _, current := range taskRiskPredictedPaths(predicted) {
		if taskRiskPathsRelated(path, current) {
			return true
		}
	}
	return false
}

func taskRiskLearningMatchesPredicted(learning taskCheckpointLearning, predicted taskPredictedContext) bool {
	for _, ref := range learning.EvidenceRefs {
		if taskRiskPathMatchesPredicted(ref, predicted) {
			return true
		}
	}
	return taskRiskPathMatchesPredicted(learning.AppliesTo, predicted)
}

func taskRiskPredictedContextWeak(predicted taskPredictedContext) bool {
	return len(predicted.PrimaryFiles) == 0 || len(taskRiskPredictedPaths(predicted)) == 0
}

func taskRiskFactMatchesQuery(queryTerms []string, feedback taskPredictedContextFeedback, learnings []taskCheckpointLearning) bool {
	if len(queryTerms) == 0 {
		return false
	}
	for _, path := range feedback.CriticalMissed {
		if taskRiskTextMatchesQuery(queryTerms, path) {
			return true
		}
	}
	for _, path := range feedback.DistractingIncluded {
		if taskRiskTextMatchesQuery(queryTerms, path) {
			return true
		}
	}
	for _, learning := range learnings {
		if taskRiskLearningMatchesQuery(queryTerms, learning) {
			return true
		}
	}
	return false
}

func taskRiskLearningMatchesQuery(queryTerms []string, learning taskCheckpointLearning) bool {
	if len(queryTerms) == 0 {
		return false
	}
	parts := []string{
		learning.LearningType,
		learning.Summary,
		learning.AppliesTo,
	}
	parts = append(parts, learning.EvidenceRefs...)
	return taskRiskTextMatchesQuery(queryTerms, strings.Join(parts, " "))
}

func taskRiskTextMatchesQuery(queryTerms []string, text string) bool {
	text = strings.ToLower(filepath.ToSlash(text))
	if strings.TrimSpace(text) == "" {
		return false
	}
	needed := 1
	if len(queryTerms) >= 2 {
		needed = 2
	}
	matches := 0
	for _, term := range queryTerms {
		if strings.Contains(text, strings.ToLower(term)) {
			matches++
			if matches >= needed {
				return true
			}
		}
	}
	return false
}

func taskRiskPredictedPaths(predicted taskPredictedContext) []string {
	paths := appendNormalizedUnique(nil, predictedFilePaths(predicted.PrimaryFiles)...)
	paths = appendNormalizedUnique(paths, predictedFilePaths(predicted.Tests)...)
	paths = appendNormalizedUnique(paths, predictedFilePaths(predicted.DocsPlansConfig)...)
	paths = appendNormalizedUnique(paths, predictedFilePaths(predicted.SupportingContext)...)
	return paths
}

func taskRiskPathsRelated(left, right string) bool {
	left = normalizeSinglePath(left)
	right = normalizeSinglePath(right)
	if left == "" || right == "" {
		return false
	}
	if containsPath([]string{left}, right) || containsPath([]string{right}, left) {
		return true
	}
	if pathArea(left) != "" && pathArea(left) == pathArea(right) {
		return true
	}
	if filepath.Dir(left) == filepath.Dir(right) {
		return true
	}
	return testCompanionStem(left) != "" && testCompanionStem(left) == testCompanionStem(right)
}

func taskRiskFactPathEvidence(fact store.TaskCheckpointFact, verb, path string) string {
	return fmt.Sprintf("task %s checkpoint %s %s `%s`", fact.TaskID, fact.CheckpointID, verb, normalizeSinglePath(path))
}

func taskRiskFactLearningEvidence(fact store.TaskCheckpointFact, learning taskCheckpointLearning) string {
	summary := strings.TrimSpace(learning.Summary)
	if summary == "" {
		summary = strings.TrimSpace(learning.LearningType)
	}
	if summary == "" {
		return ""
	}
	return fmt.Sprintf("task %s checkpoint %s learned: %s", fact.TaskID, fact.CheckpointID, summary)
}

const (
	taskFreshnessMaxScannedFiles = 5000
	taskFreshnessMaxWarnings     = 8
	taskFreshnessMaxFileBytes    = 512 * 1024
)

type taskFreshnessCandidate struct {
	Path   string
	Reason string
	Score  int
}

func taskFreshnessWarnings(repoRoot, query string, indexedCandidates []retrieval.Candidate) []taskFreshnessWarning {
	queryTerms := taskFreshnessQueryTerms(query)
	if len(queryTerms) == 0 {
		return nil
	}
	indexed := taskIndexedCandidatePaths(indexedCandidates)
	var candidates []taskFreshnessCandidate
	scanned := 0
	_ = filepath.WalkDir(repoRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel := taskRelativePath(repoRoot, path)
		if rel == "." {
			return nil
		}
		if entry.IsDir() {
			if taskFreshnessSkipDir(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if scanned >= taskFreshnessMaxScannedFiles {
			return filepath.SkipAll
		}
		scanned++
		if taskFreshnessSkipFile(rel, entry) {
			return nil
		}
		if indexed[strings.ToLower(rel)] {
			return nil
		}
		matches := taskFreshnessPathTermMatches(rel, queryTerms)
		if len(matches) < 2 && !taskFreshnessLooksLikeCompanion(rel, queryTerms) {
			return nil
		}
		reason := taskFreshnessReason(matches)
		score := len(matches)
		if taskFreshnessLooksLikeCompanion(rel, queryTerms) {
			score += 2
			if len(matches) == 0 {
				reason = "same-stem or same-package test-like path matched task terms"
			}
		}
		candidates = append(candidates, taskFreshnessCandidate{
			Path:   rel,
			Reason: reason,
			Score:  score,
		})
		return nil
	})
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Score == candidates[j].Score {
			return candidates[i].Path < candidates[j].Path
		}
		return candidates[i].Score > candidates[j].Score
	})
	var out []taskFreshnessWarning
	for _, candidate := range candidates {
		out = append(out, taskFreshnessWarning{
			Path:   candidate.Path,
			Reason: candidate.Reason,
		})
		if len(out) >= taskFreshnessMaxWarnings {
			break
		}
	}
	return out
}

func taskIndexedCandidatePaths(candidates []retrieval.Candidate) map[string]bool {
	out := map[string]bool{}
	for _, candidate := range candidates {
		for _, path := range []string{candidate.Path, candidate.Source} {
			path = strings.ToLower(strings.Trim(filepath.ToSlash(path), "/"))
			if path != "" {
				out[path] = true
				if base, _, ok := strings.Cut(path, "#"); ok && base != "" {
					out[base] = true
				}
			}
		}
	}
	return out
}

func taskFreshnessQueryTerms(query string) []string {
	stop := map[string]bool{
		"add": true, "and": true, "are": true, "but": true, "can": true, "cli": true, "fix": true,
		"for": true, "from": true, "get": true, "how": true, "make": true, "not": true, "our": true,
		"run": true, "the": true, "this": true, "use": true, "with": true,
	}
	var terms []string
	for _, raw := range strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		raw = strings.TrimSpace(raw)
		if len(raw) < 3 || stop[raw] {
			continue
		}
		terms = appendUniqueString(terms, raw)
	}
	return terms
}

func taskFreshnessSkipDir(rel string) bool {
	rel = strings.ToLower(strings.Trim(filepath.ToSlash(rel), "/"))
	if rel == "" {
		return false
	}
	if rel == ".git" || rel == "_ignore" || rel == "fixtures" || rel == "testdata" ||
		rel == "vendor" || rel == "node_modules" || rel == "dist" || rel == "build" || rel == "coverage" {
		return true
	}
	return taskGeneratedWorkspaceRelPath(rel)
}

func taskFreshnessSkipFile(rel string, entry os.DirEntry) bool {
	rel = strings.ToLower(strings.Trim(filepath.ToSlash(rel), "/"))
	if rel == "" || taskFreshnessPathExcluded(rel) {
		return true
	}
	ext := filepath.Ext(rel)
	if !taskFreshnessAllowedExt(ext) {
		return true
	}
	if strings.Contains(rel, ".generated.") || strings.Contains(rel, "/generated/") ||
		strings.HasSuffix(rel, ".gen"+ext) || strings.HasSuffix(rel, ".pb.go") {
		return true
	}
	info, err := entry.Info()
	if err != nil {
		return true
	}
	return info.Size() > taskFreshnessMaxFileBytes
}

func taskFreshnessPathExcluded(rel string) bool {
	rel = strings.Trim(filepath.ToSlash(rel), "/")
	return taskGeneratedWorkspaceRelPath(rel) ||
		strings.HasPrefix(rel, "_ignore/") ||
		strings.HasPrefix(rel, "fixtures/") ||
		strings.HasPrefix(rel, "testdata/") ||
		strings.Contains(rel, "/fixtures/") ||
		strings.Contains(rel, "/testdata/")
}

func taskGeneratedWorkspaceRelPath(rel string) bool {
	rel = strings.ToLower(strings.Trim(filepath.ToSlash(rel), "/"))
	return rel == "devspecs/tasks" ||
		strings.HasPrefix(rel, "devspecs/tasks/") ||
		rel == ".devspecs/tasks" ||
		strings.HasPrefix(rel, ".devspecs/tasks/")
}

func taskFreshnessAllowedExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".py", ".rs", ".java", ".kt", ".md", ".yaml", ".yml", ".json":
		return true
	default:
		return false
	}
}

func taskFreshnessPathTermMatches(rel string, queryTerms []string) []string {
	path := strings.ToLower(filepath.ToSlash(rel))
	var matches []string
	for _, term := range queryTerms {
		if strings.Contains(path, term) {
			matches = append(matches, term)
		}
	}
	return matches
}

func taskFreshnessLooksLikeCompanion(rel string, queryTerms []string) bool {
	rel = strings.ToLower(filepath.ToSlash(rel))
	if !(strings.Contains(rel, "_test.") || strings.Contains(rel, ".test.") || strings.Contains(rel, ".spec.")) {
		return false
	}
	return len(taskFreshnessPathTermMatches(rel, queryTerms)) > 0
}

func taskFreshnessReason(matches []string) string {
	if len(matches) == 0 {
		return "on-disk path looked task-related but was not in the indexed candidate set"
	}
	if len(matches) > 4 {
		matches = matches[:4]
	}
	return "on-disk path matched task terms but was not in the indexed candidate set: " + strings.Join(matches, ", ")
}

func predictedContextFromPack(rolePack retrieval.RoleGroupedPack, gitTrust *FindGitTrustContext) taskPredictedContext {
	var predicted taskPredictedContext
	for _, group := range rolePack.Groups {
		for _, item := range group.Items {
			file := predictedFileFromPackItem(item, group.Role)
			switch group.Role {
			case retrieval.PackRoleImplementation:
				predicted.PrimaryFiles = append(predicted.PrimaryFiles, file)
			case retrieval.PackRoleBehaviorTests:
				predicted.Tests = append(predicted.Tests, file)
			case retrieval.PackRoleBackgroundDecisions, retrieval.PackRoleConfigSchema, retrieval.PackRoleOpenWork:
				predicted.DocsPlansConfig = append(predicted.DocsPlansConfig, file)
			default:
				predicted.SupportingContext = append(predicted.SupportingContext, file)
			}
		}
	}
	for _, item := range rolePack.ExcludedNoise {
		predicted.NoiseRisks = append(predicted.NoiseRisks, predictedFileFromPackItem(item, retrieval.PackRoleExcludedNoise))
	}
	if gitTrust != nil {
		for _, receipt := range gitTrust.Receipts {
			predicted.RelatedGitReceipts = append(predicted.RelatedGitReceipts, taskGitReceipt{
				SHA:          receipt.SHA,
				ShortSHA:     receipt.ShortSHA,
				CommittedAt:  receipt.CommittedAt,
				Subject:      receipt.Subject,
				MatchedPaths: receipt.MatchedPaths,
				RelatedPaths: receipt.RelatedPaths,
				MatchedTerms: receipt.MatchedTerms,
				Signals:      receipt.Signals,
			})
			for _, path := range receipt.RelatedPaths {
				predicted.ReceiptMissingFiles = appendUniqueString(predicted.ReceiptMissingFiles, path)
			}
		}
	}
	return predicted
}

func predictedFileFromPackItem(item retrieval.PackItem, role string) taskPredictedFile {
	path := item.Path
	if path == "" {
		path = item.SourcePath
	}
	return taskPredictedFile{
		Path:     path,
		Title:    item.Title,
		Kind:     item.Kind,
		Subtype:  item.Subtype,
		Role:     role,
		Evidence: firstStrings(item.Reasons, 5),
	}
}

func relevantAreasFromPredicted(predicted taskPredictedContext) []string {
	counts := map[string]int{}
	add := func(files []taskPredictedFile) {
		for _, file := range files {
			area := pathArea(file.Path)
			if area != "" {
				counts[area]++
			}
		}
	}
	add(predicted.PrimaryFiles)
	add(predicted.Tests)
	add(predicted.DocsPlansConfig)
	add(predicted.SupportingContext)
	type areaCount struct {
		Area  string
		Count int
	}
	var ranked []areaCount
	for area, count := range counts {
		ranked = append(ranked, areaCount{Area: area, Count: count})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].Count == ranked[j].Count {
			return ranked[i].Area < ranked[j].Area
		}
		return ranked[i].Count > ranked[j].Count
	})
	var out []string
	for _, entry := range ranked {
		out = append(out, entry.Area)
		if len(out) >= 6 {
			break
		}
	}
	return out
}

func pathArea(path string) string {
	path = strings.Trim(filepath.ToSlash(path), "/")
	if path == "" {
		return ""
	}
	parts := strings.Split(path, "/")
	if len(parts) == 1 {
		return parts[0]
	}
	if parts[0] == "internal" || parts[0] == "cmd" || parts[0] == "pkg" || parts[0] == "apps" || parts[0] == "services" {
		if len(parts) >= 2 {
			return parts[0] + "/" + parts[1]
		}
	}
	return parts[0]
}

func confidenceForPredicted(predicted taskPredictedContext) taskConfidence {
	primary := confidenceByCount(len(predicted.PrimaryFiles), 2, 1)
	tests := confidenceByCount(len(predicted.Tests), 2, 1)
	docs := confidenceByCount(len(predicted.DocsPlansConfig), 2, 1)
	git := confidenceByCount(len(predicted.RelatedGitReceipts), 2, 1)
	noise := "low"
	if len(predicted.NoiseRisks) >= 3 {
		noise = "high"
	} else if len(predicted.NoiseRisks) > 0 {
		noise = "medium"
	}

	completeness := "low"
	if primary == "high" && tests != "low" && noise != "high" {
		completeness = "medium"
	}
	if primary == "high" && tests == "high" && docs != "low" && git != "low" && noise == "low" {
		completeness = "high"
	}

	var why []string
	if len(predicted.PrimaryFiles) > 0 {
		why = append(why, fmt.Sprintf("found %d likely primary file(s)", len(predicted.PrimaryFiles)))
	} else {
		why = append(why, "no clear primary implementation file was found")
	}
	if len(predicted.Tests) > 0 {
		why = append(why, fmt.Sprintf("found %d likely test file(s)", len(predicted.Tests)))
	} else {
		why = append(why, "test companion coverage was not evident from the initial pack")
	}
	if len(predicted.RelatedGitReceipts) > 0 {
		why = append(why, fmt.Sprintf("found %d related Git receipt(s)", len(predicted.RelatedGitReceipts)))
	}
	if len(predicted.NoiseRisks) > 0 {
		why = append(why, fmt.Sprintf("%d file(s) were downgraded as likely noise", len(predicted.NoiseRisks)))
	}

	return taskConfidence{
		PrimaryFileConfidence:  primary,
		TestCoverageConfidence: tests,
		DocsConfigConfidence:   docs,
		GitReceiptConfidence:   git,
		NoiseRisk:              noise,
		PackCompleteness:       completeness,
		Why:                    why,
		AgentInstruction:       "Validate the test and integration surface before editing. Record critical misses and distracting inclusions in the slice result or a task checkpoint.",
	}
}

func confidenceByCount(count, highAt, mediumAt int) string {
	if count >= highAt {
		return "high"
	}
	if count >= mediumAt {
		return "medium"
	}
	return "low"
}

func renderTaskIndex(manifest taskManifest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Task %s\n\n", manifest.TaskID)
	fmt.Fprintln(&b, "## Task")
	fmt.Fprintf(&b, "%s\n\n", manifest.Query)
	fmt.Fprintln(&b, "## Status")
	fmt.Fprintf(&b, "%s\n\n", manifest.Status)
	fmt.Fprintln(&b, "## Series")
	fmt.Fprintf(&b, "%s\n\n", defaultTaskSeries(manifest.Series))
	fmt.Fprintln(&b, "## Profile")
	fmt.Fprintf(&b, "%s\n\n", defaultTaskProfile(manifest.Profile))
	fmt.Fprintln(&b, "## Created At")
	fmt.Fprintf(&b, "%s\n\n", manifest.CreatedAt)
	fmt.Fprintln(&b, "## Original Query")
	fmt.Fprintf(&b, "%s\n\n", manifest.Query)
	fmt.Fprintln(&b, "## Repo / Workspace")
	fmt.Fprintf(&b, "- Repo: `%s`\n", manifest.RepoRoot)
	fmt.Fprintf(&b, "- Workspace: `%s`\n\n", manifest.Workspace)
	writeTaskWorkspaceLinkSection(&b, manifest)
	fmt.Fprintln(&b, "## Resources")
	fmt.Fprintf(&b, "- `%s`\n", taskManifestFilename)
	for _, slice := range manifest.Artifacts.Slices {
		fmt.Fprintf(&b, "- `%s`\n", slice.Plan)
		fmt.Fprintf(&b, "- `%s`\n", slice.Result)
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Task Slices")
	if len(manifest.Artifacts.Slices) == 0 {
		fmt.Fprintln(&b, "No named slice artifacts were recorded in the manifest.")
	} else {
		for _, slice := range manifest.Artifacts.Slices {
			fmt.Fprintf(&b, "- %s: %s", slice.ID, slice.Title)
			if slice.ParentID != "" {
				fmt.Fprintf(&b, " (iteration of %s", slice.ParentID)
				if slice.Reason != "" {
					fmt.Fprintf(&b, ", reason: %s", slice.Reason)
				}
				fmt.Fprint(&b, ")")
			}
			var state []string
			if slice.Stage != "" {
				state = append(state, "stage: "+slice.Stage)
			}
			if slice.Decision != "" {
				state = append(state, "decision: "+slice.Decision)
			}
			if slice.LatestCheckpoint != "" {
				state = append(state, "checkpoint: "+slice.LatestCheckpoint)
			}
			if slice.LatestCheckpointID != "" {
				state = append(state, "checkpoint_id: "+slice.LatestCheckpointID)
			}
			if len(state) > 0 {
				fmt.Fprintf(&b, " [%s]", strings.Join(state, ", "))
			}
			fmt.Fprintf(&b, ". Plan: `%s`. Result: `%s`.\n", slice.Plan, slice.Result)
		}
	}
	fmt.Fprintln(&b)
	writeStringList(&b, "Relevant Map Areas", manifest.Predicted.RelevantAreas, "No strong map area was inferred from the initial pack.")
	writePredictedFiles(&b, "Likely Primary Files", manifest.Predicted.PrimaryFiles)
	writePredictedFiles(&b, "Likely Tests", manifest.Predicted.Tests)
	writePredictedFiles(&b, "Likely Docs / Plans / Config", manifest.Predicted.DocsPlansConfig)
	writePredictedFiles(&b, "Supporting Context", manifest.Predicted.SupportingContext)
	writeGitReceipts(&b, manifest.Predicted)
	writePredictedFiles(&b, "Noise Risks", manifest.Predicted.NoiseRisks)
	writeFreshnessWarnings(&b, manifest.FreshnessWarnings)
	writeTaskRiskCards(&b, manifest.RiskCards)
	writeTaskAdvisoryFiles(&b, manifest.AdvisoryFiles)
	fmt.Fprintln(&b, "## Known Knowns")
	for _, known := range taskKnownKnowns(manifest) {
		fmt.Fprintf(&b, "- %s\n", known)
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Known Unknowns")
	for _, unknown := range taskKnownUnknowns(manifest) {
		fmt.Fprintf(&b, "- %s\n", unknown)
	}
	fmt.Fprintln(&b)
	confidence := manifest.Confidence
	if taskProfileIsGreenfield(manifest) {
		confidence.AgentInstruction = "Use the evidence to define the first bounded planning artifact, evaluation signal, and next-slice decision before implementation scope expands."
	}
	writeConfidenceSummary(&b, confidence)
	first := firstTaskSliceArtifact(manifest.Artifacts)
	fmt.Fprintln(&b, "## Suggested Starting Slice")
	if first.Plan != "" {
		if taskProfileIsGreenfield(manifest) {
			fmt.Fprintf(&b, "Use `%s` as the first bounded planning slice in this task thread. Refine claims, interfaces, evaluation shape, and unknowns before committing to implementation scope.\n", first.Plan)
		} else {
			fmt.Fprintf(&b, "Use `%s` as the first bounded plan in this task thread. Refine it before editing if primary files, tests, or integration points look incomplete.\n", first.Plan)
		}
	} else {
		if taskProfileIsGreenfield(manifest) {
			fmt.Fprintln(&b, "Start by refining the first bounded planning slice in this task thread before committing to implementation scope.")
		} else {
			fmt.Fprintln(&b, "Start by refining the first bounded plan in this task thread before editing.")
		}
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Agent Preflight Checklist")
	if taskProfileIsGreenfield(manifest) {
		fmt.Fprintln(&b, "- [ ] Treat predicted files as evidence, not required edit targets.")
		fmt.Fprintln(&b, "- [ ] Identify the claim, interface, adapter, data model, or evaluation shape this slice should settle.")
		fmt.Fprintln(&b, "- [ ] Record assumptions, known unknowns, and the chosen next artifact before widening scope.")
	} else {
		fmt.Fprintln(&b, "- [ ] Verify the likely primary files against the repo before editing.")
		fmt.Fprintln(&b, "- [ ] Search for same-package or same-command tests if test confidence is not high.")
		fmt.Fprintln(&b, "- [ ] Check receipt-touched related files before assuming the pack is complete.")
	}
	if first.Result != "" {
		if taskProfileIsGreenfield(manifest) {
			fmt.Fprintf(&b, "- [ ] Record evidence reviewed, decisions made, open questions, and next-slice recommendation in `%s` or `ds task checkpoint`.\n", first.Result)
		} else {
			fmt.Fprintf(&b, "- [ ] Record files actually read, edited, tests run, misses, and noise in `%s` or `ds task checkpoint`.\n", first.Result)
		}
	} else {
		if taskProfileIsGreenfield(manifest) {
			fmt.Fprintln(&b, "- [ ] Record evidence reviewed, decisions made, open questions, and next-slice recommendation in the slice result or `ds task checkpoint`.")
		} else {
			fmt.Fprintln(&b, "- [ ] Record files actually read, edited, tests run, misses, and noise in the slice result or `ds task checkpoint`.")
		}
	}
	if manifest.Durability.Required {
		fmt.Fprintf(&b, "- [ ] After all slices are terminal, complete the one-time durable record review at `%s00`; record none, recorded artifacts, or a deferred target.\n", defaultTaskSeries(manifest.Series))
	}
	return b.String()
}

func renderTaskSlicePlan(manifest taskManifest, slice taskSliceArtifact) string {
	if taskProfileIsGreenfield(manifest) {
		return renderTaskGreenfieldSlicePlan(manifest, slice)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Task %s %s Plan\n\n", manifest.TaskID, slice.ID)
	fmt.Fprintln(&b, "## Goal")
	fmt.Fprintf(&b, "%s\n\n", slice.Title)
	fmt.Fprintln(&b, "## Description")
	fmt.Fprintf(&b, "Create a bounded implementation slice for `%s`. This plan is grounded by the task index preflight, but it is not authoritative; confirm predicted files and tests before making edits.\n", manifest.Query)
	fmt.Fprintln(&b)
	writeTaskWorkspaceLinkSection(&b, manifest)
	fmt.Fprintln(&b, "## Resources")
	if manifest.Artifacts.Index != "" {
		fmt.Fprintf(&b, "- `%s`\n", manifest.Artifacts.Index)
	}
	if slice.Result != "" {
		fmt.Fprintf(&b, "- `%s`\n", slice.Result)
	}
	fmt.Fprintln(&b, "- `task.json`")
	resources := firstPredictedResources(manifest.Predicted)
	for _, file := range firstAdvisoryResources(manifest.AdvisoryFiles) {
		resources = appendNormalizedUnique(resources, file)
	}
	for _, file := range resources {
		fmt.Fprintf(&b, "- `%s`\n", file)
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Starting Context")
	writeInlinePredictedFiles(&b, "Files to Inspect First", manifest.Predicted.PrimaryFiles)
	writeInlinePredictedFiles(&b, "Tests to Inspect First", manifest.Predicted.Tests)
	writeInlineAdvisoryFiles(&b, manifest.AdvisoryFiles)
	fmt.Fprintln(&b, "## Expected Change Surface")
	if len(manifest.Predicted.PrimaryFiles) == 0 {
		leads := taskAdvisorySourceLeads(manifest.AdvisoryFiles)
		if len(leads) == 0 {
			fmt.Fprintln(&b, "- Unknown. Identify the primary file before editing.")
		} else {
			fmt.Fprintln(&b, "- No pack-ranked primary file. Verify these checkpoint leads before choosing an edit target:")
			for _, file := range leads {
				fmt.Fprintf(&b, "  - `%s`\n", file.Path)
			}
		}
	} else {
		for _, file := range manifest.Predicted.PrimaryFiles {
			fmt.Fprintf(&b, "- `%s`\n", file.Path)
		}
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Out-of-Scope Areas")
	fmt.Fprintln(&b, "- Replanning the whole thread unless evidence says this slice should split or be superseded.")
	fmt.Fprintln(&b, "- Broad pack-ranking changes unless they are necessary for this task.")
	fmt.Fprintln(&b, "- Treating the generated context as complete without verification.")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Risks")
	for _, unknown := range taskKnownUnknowns(manifest) {
		fmt.Fprintf(&b, "- %s\n", unknown)
	}
	writeTaskRiskCardBullets(&b, manifest.RiskCards)
	if len(manifest.Predicted.NoiseRisks) > 0 {
		fmt.Fprintln(&b, "- Initial pack includes downgraded noise candidates; avoid editing them unless verification supports it.")
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Success Criteria")
	fmt.Fprintln(&b, "- [ ] Primary implementation surface is verified before edits.")
	fmt.Fprintln(&b, "- [ ] Relevant tests are found or the test-surface miss is recorded.")
	fmt.Fprintln(&b, "- [ ] Changes stay inside the bounded slice.")
	fmt.Fprintln(&b, "- [ ] A checkpoint records actual files, tests, misses, noise, and decision.")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Tasks")
	fmt.Fprintln(&b, "- [ ] Inspect the predicted primary files.")
	fmt.Fprintln(&b, "- [ ] Inspect same-package, same-stem, or receipt-related tests.")
	fmt.Fprintln(&b, "- [ ] Refine the slice if context is incomplete.")
	fmt.Fprintln(&b, "- [ ] Implement the smallest useful change.")
	fmt.Fprintln(&b, "- [ ] Run focused validation.")
	if slice.Result != "" {
		fmt.Fprintf(&b, "- [ ] Update `%s` or run `ds task checkpoint`.\n", slice.Result)
	} else {
		fmt.Fprintln(&b, "- [ ] Update the slice result or run `ds task checkpoint`.")
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Decision Gates")
	fmt.Fprintln(&b, "- Promote: the workspace was useful enough and misses are actionable.")
	fmt.Fprintln(&b, "- Improve: useful start, but incomplete/noisy enough to require template or retrieval changes.")
	fmt.Fprintln(&b, "- Rework: task workspace feels like planning overhead or fails to capture useful evidence.")
	fmt.Fprintln(&b, "- Rollback: workspace creates false confidence or worsens agent performance.")
	fmt.Fprintln(&b, "- Block: external input or a missing prerequisite prevents useful progress.")
	return b.String()
}

func renderTaskGreenfieldSlicePlan(manifest taskManifest, slice taskSliceArtifact) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Task %s %s Plan\n\n", manifest.TaskID, slice.ID)
	fmt.Fprintln(&b, "## Goal")
	fmt.Fprintf(&b, "%s\n\n", slice.Title)
	fmt.Fprintln(&b, "## Description")
	fmt.Fprintf(&b, "Create a bounded planning slice for `%s`. Use the task index as evidence, then settle the claim, interface, evaluation shape, and known unknowns needed before implementation scope expands.\n", manifest.Query)
	fmt.Fprintln(&b)
	writeTaskWorkspaceLinkSection(&b, manifest)
	fmt.Fprintln(&b, "## Resources")
	if manifest.Artifacts.Index != "" {
		fmt.Fprintf(&b, "- `%s`\n", manifest.Artifacts.Index)
	}
	if slice.Result != "" {
		fmt.Fprintf(&b, "- `%s`\n", slice.Result)
	}
	fmt.Fprintln(&b, "- `task.json`")
	for _, file := range firstPredictedResources(manifest.Predicted) {
		fmt.Fprintf(&b, "- `%s`\n", file)
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Starting Context")
	writeGreenfieldEvidenceFiles(&b, "Evidence to Review", manifest.Predicted.PrimaryFiles, "No likely primary files were found; identify the first artifact from the repo and task goal.")
	writeGreenfieldEvidenceFiles(&b, "Test or Evaluation Signals", manifest.Predicted.Tests, "No likely tests were found; define the first useful validation signal.")
	fmt.Fprintln(&b, "## Expected Change Surface")
	fmt.Fprintln(&b, "- Planning artifacts, acceptance checks, interface notes, eval cards, or test design.")
	fmt.Fprintln(&b, "- Implementation code only if the slice explicitly narrows to one low-risk first artifact.")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Out-of-Scope Areas")
	fmt.Fprintln(&b, "- Treating a greenfield planning slice as permission to implement the full thread.")
	fmt.Fprintln(&b, "- Broad retrieval or pack-ranking changes unless the slice is explicitly about DevSpecs itself.")
	fmt.Fprintln(&b, "- Assuming the generated context is complete without recording verification.")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Risks")
	for _, unknown := range taskKnownUnknowns(manifest) {
		fmt.Fprintf(&b, "- %s\n", unknown)
	}
	writeTaskRiskCardBullets(&b, manifest.RiskCards)
	if len(manifest.Predicted.NoiseRisks) > 0 {
		fmt.Fprintln(&b, "- Initial pack includes downgraded noise candidates; keep them as reference only unless verification supports them.")
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Success Criteria")
	fmt.Fprintln(&b, "- [ ] The slice states the product or engineering claim being settled.")
	fmt.Fprintln(&b, "- [ ] Interfaces, adapters, data model, or evaluation shape are named at the right level of detail.")
	fmt.Fprintln(&b, "- [ ] Known unknowns and assumptions are recorded.")
	fmt.Fprintln(&b, "- [ ] The next slice recommendation is promote, improve, rework, rollback, or block.")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Tasks")
	fmt.Fprintln(&b, "- [ ] Review the task index and any likely evidence files.")
	fmt.Fprintln(&b, "- [ ] Define the first claim, interface, adapter, data model, or evaluation target.")
	fmt.Fprintln(&b, "- [ ] Draft the smallest useful planning artifact for that target.")
	fmt.Fprintln(&b, "- [ ] Decide whether the next slice should implement, evaluate, improve, rework, rollback, or block.")
	if slice.Result != "" {
		fmt.Fprintf(&b, "- [ ] Update `%s` or run `ds task checkpoint`.\n", slice.Result)
	} else {
		fmt.Fprintln(&b, "- [ ] Update the slice result or run `ds task checkpoint`.")
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Decision Gates")
	fmt.Fprintln(&b, "- Promote: the planning slice gives the next agent a bounded, useful unit of work.")
	fmt.Fprintln(&b, "- Improve: the slice is directionally useful but needs another planning iteration.")
	fmt.Fprintln(&b, "- Rework: the plan chose the wrong claim, artifact, or evaluation target.")
	fmt.Fprintln(&b, "- Rollback: the scaffold added noise or false confidence.")
	fmt.Fprintln(&b, "- Block: external input or a missing prerequisite prevents useful progress.")
	return b.String()
}

func renderTaskSliceResultTemplate(manifest taskManifest, slice taskSliceArtifact) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Task %s %s Result\n\n", manifest.TaskID, slice.ID)
	fmt.Fprintln(&b, "## Summary")
	fmt.Fprintf(&b, "- Target: `%s` - %s\n", slice.ID, slice.Title)
	fmt.Fprintln(&b, "- Outcome: -")
	fmt.Fprintln(&b)
	writeTaskWorkspaceLinkSection(&b, manifest)
	writeTaskCompletionContractTemplate(&b, slice.ID, slice.Title)
	fmt.Fprintln(&b, "## Changed Files")
	fmt.Fprintln(&b, "-")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Tests")
	fmt.Fprintln(&b, "-")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Decision")
	fmt.Fprintln(&b, "-")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Follow-up")
	fmt.Fprintln(&b, "-")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## References")
	if manifest.Artifacts.Index != "" {
		fmt.Fprintf(&b, "- `%s`\n", manifest.Artifacts.Index)
	}
	if slice.Plan != "" {
		fmt.Fprintf(&b, "- `%s`\n", slice.Plan)
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Checkpoints")
	fmt.Fprintf(&b, "- Use `ds task checkpoint %s --target %s` to append structured evidence.\n", manifest.TaskID, slice.ID)
	return b.String()
}

func writeTaskCompletionContractTemplate(b *strings.Builder, target, title string) {
	fmt.Fprintln(b, "## Completion Contract")
	fmt.Fprintf(b, "- Attempted slice: `%s` - %s\n", target, title)
	fmt.Fprintln(b, "- Gate tested: promote, improve, rework, rollback, or block")
	fmt.Fprintln(b, "- What changed: -")
	fmt.Fprintln(b, "- Evidence for decision: -")
	fmt.Fprintln(b, "- What remains: -")
	fmt.Fprintln(b, "- Next iteration: -")
	fmt.Fprintln(b)
}

func writeTaskWorkspaceLinkSection(b *strings.Builder, manifest taskManifest) {
	link := taskWorkspaceLinkFromManifest(manifest)
	if !hasTaskWorkspaceLink(link) {
		return
	}
	fmt.Fprintln(b, "## Workspace Link")
	fmt.Fprintln(b, "```yaml")
	if link.WorkspaceID != "" {
		fmt.Fprintf(b, "workspace_id: %s\n", yamlScalar(link.WorkspaceID))
	}
	if link.WorkspaceRoot != "" {
		fmt.Fprintf(b, "workspace_root: %s\n", yamlScalar(link.WorkspaceRoot))
	}
	if link.ParentChange != "" {
		fmt.Fprintf(b, "parent_change: %s\n", yamlScalar(link.ParentChange))
	}
	if link.RepoAlias != "" {
		fmt.Fprintf(b, "repo_alias: %s\n", yamlScalar(link.RepoAlias))
	}
	fmt.Fprintln(b, "```")
	fmt.Fprintln(b)
}

func writePredictedFiles(b *strings.Builder, title string, files []taskPredictedFile) {
	fmt.Fprintf(b, "## %s\n", title)
	if len(files) == 0 {
		fmt.Fprintln(b, "None found in the initial preflight.")
		fmt.Fprintln(b)
		return
	}
	for _, file := range files {
		if file.Path != "" {
			fmt.Fprintf(b, "- `%s`", file.Path)
		} else {
			fmt.Fprintf(b, "- `%s`", file.Title)
		}
		if file.Title != "" && file.Title != file.Path {
			fmt.Fprintf(b, " - %s", file.Title)
		}
		fmt.Fprintln(b)
		if len(file.Evidence) > 0 {
			fmt.Fprintf(b, "  Evidence: %s\n", strings.Join(firstStrings(file.Evidence, 3), "; "))
		}
	}
	fmt.Fprintln(b)
}

func writeFreshnessWarnings(b *strings.Builder, warnings []taskFreshnessWarning) {
	if len(warnings) == 0 {
		return
	}
	fmt.Fprintln(b, "## Freshness Warnings")
	fmt.Fprintln(b, "These on-disk paths match the task wording but were not present in the indexed candidate set. Treat them as stale-index risk, not proof that the initial pack is wrong.")
	fmt.Fprintln(b)
	for _, warning := range warnings {
		fmt.Fprintf(b, "- `%s`", warning.Path)
		if warning.Reason != "" {
			fmt.Fprintf(b, " - %s", warning.Reason)
		}
		fmt.Fprintln(b)
	}
	fmt.Fprintln(b)
}

func writeTaskRiskCards(b *strings.Builder, cards []taskRiskCard) {
	if len(cards) == 0 {
		return
	}
	fmt.Fprintln(b, "## Risk Cards")
	fmt.Fprintln(b, "Evidence-backed checks to run before trusting the initial task context. These are not required edit targets.")
	fmt.Fprintln(b)
	for _, card := range cards {
		fmt.Fprintf(b, "- %s [%s, %s]\n", card.Title, card.Severity, card.Source)
		if card.AgentCheck != "" {
			fmt.Fprintf(b, "  Agent check: %s\n", card.AgentCheck)
		}
		if len(card.Evidence) > 0 {
			fmt.Fprintf(b, "  Evidence: %s\n", strings.Join(firstStrings(card.Evidence, taskRiskEvidenceLimit), "; "))
		}
	}
	fmt.Fprintln(b)
}

func writeTaskAdvisoryFiles(b *strings.Builder, files []taskAdvisoryFile) {
	if len(files) == 0 {
		return
	}
	fmt.Fprintln(b, "## Checkpoint Leads")
	fmt.Fprintln(b, "The current pack is weak, so these compact checkpoint facts are verification leads only. They are not pack-ranked edit targets.")
	fmt.Fprintln(b)
	for _, file := range files {
		fmt.Fprintf(b, "- `%s` [%s, %s]\n", file.Path, file.Kind, file.Source)
		if file.AgentCheck != "" {
			fmt.Fprintf(b, "  Agent check: %s\n", file.AgentCheck)
		}
		if len(file.Evidence) > 0 {
			fmt.Fprintf(b, "  Evidence: %s\n", strings.Join(firstStrings(file.Evidence, taskRiskEvidenceLimit), "; "))
		}
	}
	fmt.Fprintln(b)
}

func writeTaskRiskCardBullets(b *strings.Builder, cards []taskRiskCard) {
	for _, card := range cards {
		if card.Title == "" {
			continue
		}
		fmt.Fprintf(b, "- %s: %s", card.Title, card.AgentCheck)
		if len(card.Evidence) > 0 {
			fmt.Fprintf(b, " Evidence: %s.", strings.Join(firstStrings(card.Evidence, 2), "; "))
		}
		fmt.Fprintln(b)
	}
}

func writeInlinePredictedFiles(b *strings.Builder, title string, files []taskPredictedFile) {
	fmt.Fprintf(b, "### %s\n", title)
	if len(files) == 0 {
		fmt.Fprintln(b, "- No pack-ranked files. Verify checkpoint leads below or search before editing.")
		fmt.Fprintln(b)
		return
	}
	for _, file := range files {
		fmt.Fprintf(b, "- `%s`\n", file.Path)
	}
	fmt.Fprintln(b)
}

func writeInlineAdvisoryFiles(b *strings.Builder, files []taskAdvisoryFile) {
	if len(files) == 0 {
		return
	}
	fmt.Fprintln(b, "### Checkpoint Leads")
	fmt.Fprintln(b, "Verify these prior checkpoint facts before widening search. They are not files the initial pack ranked as primary.")
	for _, file := range files {
		fmt.Fprintf(b, "- `%s` [%s]", file.Path, file.Kind)
		if file.AgentCheck != "" {
			fmt.Fprintf(b, " - %s", file.AgentCheck)
		}
		fmt.Fprintln(b)
		if len(file.Evidence) > 0 {
			fmt.Fprintf(b, "  Evidence: %s\n", strings.Join(firstStrings(file.Evidence, 2), "; "))
		}
	}
	fmt.Fprintln(b)
}

func writeGreenfieldEvidenceFiles(b *strings.Builder, title string, files []taskPredictedFile, empty string) {
	fmt.Fprintf(b, "### %s\n", title)
	if len(files) == 0 {
		fmt.Fprintf(b, "- %s\n\n", empty)
		return
	}
	for _, file := range files {
		fmt.Fprintf(b, "- `%s`\n", file.Path)
	}
	fmt.Fprintln(b)
}

func writeGitReceipts(b *strings.Builder, predicted taskPredictedContext) {
	fmt.Fprintln(b, "## Related Git Receipts")
	if len(predicted.RelatedGitReceipts) == 0 {
		fmt.Fprintln(b, "None found from packed paths.")
		fmt.Fprintln(b)
		return
	}
	for _, receipt := range predicted.RelatedGitReceipts {
		label := receipt.ShortSHA
		if label == "" {
			label = receipt.SHA
		}
		fmt.Fprintf(b, "- `%s`", label)
		if receipt.CommittedAt != "" {
			fmt.Fprintf(b, " %s", receipt.CommittedAt)
		}
		fmt.Fprintf(b, " - %s\n", receipt.Subject)
		if len(receipt.MatchedPaths) > 0 {
			fmt.Fprintf(b, "  Matched paths: `%s`\n", strings.Join(receipt.MatchedPaths, "`, `"))
		}
		if len(receipt.RelatedPaths) > 0 {
			fmt.Fprintf(b, "  Related touched files not predicted: `%s`\n", strings.Join(receipt.RelatedPaths, "`, `"))
		}
	}
	fmt.Fprintln(b)
}

func writeStringList(b *strings.Builder, title string, values []string, empty string) {
	fmt.Fprintf(b, "## %s\n", title)
	if len(values) == 0 {
		fmt.Fprintf(b, "%s\n\n", empty)
		return
	}
	for _, value := range values {
		fmt.Fprintf(b, "- `%s`\n", value)
	}
	fmt.Fprintln(b)
}

func writeConfidenceSummary(b *strings.Builder, confidence taskConfidence) {
	fmt.Fprintln(b, "## Confidence Summary")
	fmt.Fprintf(b, "- Primary file confidence: %s\n", confidence.PrimaryFileConfidence)
	fmt.Fprintf(b, "- Test coverage confidence: %s\n", confidence.TestCoverageConfidence)
	fmt.Fprintf(b, "- Docs/config coverage confidence: %s\n", confidence.DocsConfigConfidence)
	fmt.Fprintf(b, "- Git receipt confidence: %s\n", confidence.GitReceiptConfidence)
	fmt.Fprintf(b, "- Noise risk: %s\n", confidence.NoiseRisk)
	fmt.Fprintf(b, "- Pack completeness: %s\n", confidence.PackCompleteness)
	if len(confidence.Why) > 0 {
		fmt.Fprintln(b)
		fmt.Fprintln(b, "Why:")
		for _, why := range confidence.Why {
			fmt.Fprintf(b, "- %s\n", why)
		}
	}
	fmt.Fprintln(b)
	fmt.Fprintln(b, "Agent instruction:")
	fmt.Fprintf(b, "%s\n\n", confidence.AgentInstruction)
}

func taskKnownKnowns(manifest taskManifest) []string {
	var out []string
	if len(manifest.Predicted.PrimaryFiles) > 0 {
		out = append(out, "The preflight found likely primary implementation files.")
	}
	if len(manifest.Predicted.Tests) > 0 {
		out = append(out, "The preflight found likely behavior/test artifacts.")
	}
	if len(manifest.Predicted.RelatedGitReceipts) > 0 {
		out = append(out, "Git receipts provide historical trust evidence for packed paths.")
	}
	if len(out) == 0 {
		out = append(out, "The task workspace was created, but the initial evidence is sparse.")
	}
	return out
}

func taskKnownUnknowns(manifest taskManifest) []string {
	var out []string
	if len(manifest.Predicted.PrimaryFiles) == 0 {
		out = append(out, "Primary implementation surface is unknown.")
	}
	if len(manifest.Predicted.Tests) == 0 {
		out = append(out, "Relevant tests may be missing from the initial pack.")
	}
	if len(manifest.Predicted.ReceiptMissingFiles) > 0 {
		out = append(out, "Related Git receipts touched files that were not admitted to the initial context.")
	}
	if len(manifest.FreshnessWarnings) > 0 {
		out = append(out, "Task-related on-disk paths may be missing from the indexed candidate set.")
	}
	if manifest.Confidence.PackCompleteness != "high" {
		if taskProfileIsGreenfield(manifest) {
			out = append(out, "Pack completeness is not high; verify the working set before committing to implementation scope.")
		} else {
			out = append(out, "Pack completeness is not high; verify the working set before editing.")
		}
	}
	return uniqueStrings(out)
}

func firstPredictedResources(predicted taskPredictedContext) []string {
	var out []string
	for _, list := range [][]taskPredictedFile{
		predicted.PrimaryFiles,
		predicted.Tests,
		predicted.DocsPlansConfig,
		predicted.SupportingContext,
	} {
		for _, file := range list {
			if file.Path != "" {
				out = appendUniqueString(out, file.Path)
			}
			if len(out) >= 8 {
				return out
			}
		}
	}
	return out
}

func firstAdvisoryResources(files []taskAdvisoryFile) []string {
	var out []string
	for _, file := range files {
		if file.Path != "" {
			out = appendUniqueString(out, file.Path)
		}
		if len(out) >= 8 {
			return out
		}
	}
	return out
}

func taskAdvisorySourceLeads(files []taskAdvisoryFile) []taskAdvisoryFile {
	var out []taskAdvisoryFile
	for _, file := range files {
		switch file.Kind {
		case "prior-source", "prior-edited-source", "prior-missed-file", "prior-evidence":
			out = append(out, file)
		}
	}
	return firstTaskAdvisoryFiles(out, 3)
}

func runTaskCheckpoint(cmd *cobra.Command, taskID string, opts taskCheckpointOptions) error {
	opts, err := resolveTaskCheckpointTextInputs(cmd, opts)
	if err != nil {
		return err
	}
	target, err := checkpointTargetFromOptions(opts)
	if err != nil {
		return err
	}
	if target == "" {
		threadTarget, found, threadErr := resolveTaskThreadTarget(cmd, opts.Dir, taskID)
		if threadErr != nil {
			return threadErr
		}
		if found {
			target = threadTarget
		}
	}
	resolvedTaskID, resolvedSlice, err := resolveTaskTargetArgument(cmd, opts.Dir, taskID, target)
	if err != nil {
		return err
	}
	taskID = strings.TrimSpace(resolvedTaskID)
	if strings.TrimSpace(target) == "" && resolvedSlice != "" {
		opts.Slice = resolvedSlice
	} else {
		opts.Slice = target
	}
	if err := validateTaskID(taskID); err != nil {
		return err
	}
	if !isAllowedValue(opts.Stage, taskLifecycleStages) {
		return fmt.Errorf("invalid stage %q; valid values: %s", opts.Stage, strings.Join(taskLifecycleStages, ", "))
	}
	if opts.Decision != "" && !isAllowedValue(opts.Decision, taskDecisions) {
		return fmt.Errorf("invalid decision %q; valid values: %s", opts.Decision, strings.Join(taskDecisions, ", "))
	}
	if opts.NextDecision != "" && !isAllowedValue(opts.NextDecision, taskDecisions) {
		return fmt.Errorf("invalid next decision %q; valid values: %s", opts.NextDecision, strings.Join(taskDecisions, ", "))
	}
	repoRoot, workspace, manifest, err := loadTaskWorkspaceManifest(cmd, opts.Dir, taskID)
	if err != nil {
		return err
	}
	opts = normalizeTaskCheckpointOptions(opts)
	opts = captureTaskCheckpointGitEvidence(repoRoot, opts)
	opts, err = captureTaskCheckpointRunLogs(repoRoot, opts)
	if err != nil {
		return err
	}
	selectedSlice, err := taskSliceForCheckpoint(manifest, opts.Slice)
	if err != nil {
		return err
	}
	opts, err = validateTaskDurabilityCheckpoint(repoRoot, workspace, manifest, selectedSlice, opts)
	if err != nil {
		return err
	}
	if strings.TrimSpace(selectedSlice.Result) == "" {
		return fmt.Errorf("selected task slice %q has no result artifact", selectedSlice.ID)
	}
	now := taskCheckpointClock().UTC()
	if opts.Draft {
		return runTaskCheckpointDraft(cmd, taskID, repoRoot, workspace, manifest, selectedSlice, opts, now)
	}
	if opts.Index {
		if err := preflightTaskIndexMutation(cmd); err != nil {
			return err
		}
	}
	mutationLease, err := acquireTaskMutation(cmd.Context(), workspace)
	if err != nil {
		return err
	}
	mutationLocked := true
	defer func() {
		if mutationLocked {
			_ = mutationLease.Release()
		}
	}()
	manifest, err = readTaskManifest(filepath.Join(workspace, taskManifestFilename))
	if err != nil {
		return err
	}
	persistedUpdatedAt := manifest.UpdatedAt
	manifest, err = reconcileTaskManifestLifecycle(workspace, manifest)
	if err != nil {
		return fmt.Errorf("reconcile task checkpoint events: %w", err)
	}
	selectedSlice, err = taskSliceForCheckpoint(manifest, opts.Slice)
	if err != nil {
		return err
	}
	opts, err = validateTaskDurabilityCheckpoint(repoRoot, workspace, manifest, selectedSlice, opts)
	if err != nil {
		return err
	}
	events, err := readTaskCheckpointEvents(workspace, manifest.TaskID)
	if err != nil {
		return err
	}
	opts.Supersedes, err = checkpointSupersedesForWrite(events, selectedSlice.ID, opts.Supersedes)
	if err != nil {
		return err
	}
	checkpointDir := filepath.Join(workspace, "checkpoints")
	if err := os.MkdirAll(checkpointDir, 0o755); err != nil {
		return fmt.Errorf("create checkpoint dir: %w", err)
	}
	checkpointStemBase := taskCheckpointStem(now.Format("20060102-150405"), selectedSlice.ID, opts.Stage)
	checkpointStem, checkpointPath, checkpointJSONPath, err := nextTaskCheckpointPaths(checkpointDir, checkpointStemBase)
	if err != nil {
		return err
	}
	checkpointID := taskCheckpointID(selectedSlice.ID, opts.Stage, now)
	if checkpointStem != checkpointStemBase {
		checkpointID += "-" + strings.TrimPrefix(checkpointStem, checkpointStemBase+"-")
	}
	record := buildTaskCheckpointRecord(manifest, opts, selectedSlice, checkpointID, now, repoRoot)
	jsonRel := taskRelativePath(workspace, checkpointJSONPath)
	body := renderTaskCheckpoint(manifest, selectedSlice, opts, now, checkpointID, jsonRel)
	if err := writeTaskCheckpointRecord(checkpointJSONPath, record); err != nil {
		return err
	}
	if err := writeNewAtomicFile(checkpointPath, []byte(body), 0o644); err != nil {
		return fmt.Errorf("checkpoint event %s was published, but Markdown projection failed; do not retry blindly: %w", checkpointID, err)
	}
	resultPath := filepath.Join(workspace, selectedSlice.Result)
	if err := appendTaskCheckpointToResult(resultPath, checkpointPath, checkpointJSONPath, workspace, selectedSlice, opts, now); err != nil {
		return fmt.Errorf("checkpoint event %s was published, but result projection failed; do not retry blindly: %w", checkpointID, err)
	}
	applyTaskTargetState(&manifest, selectedSlice.ID, opts.Stage, opts.Decision, now)
	applyTaskDurabilityReview(&manifest, selectedSlice, opts, now)
	applyTaskTargetCheckpointRefs(&manifest, selectedSlice.ID, checkpointID, taskRelativePath(workspace, checkpointPath), jsonRel)
	if err := writeTaskManifest(filepath.Join(workspace, taskManifestFilename), taskManifestForSliceCheckpointWrite(manifest, selectedSlice.ID, persistedUpdatedAt)); err != nil {
		return fmt.Errorf("checkpoint event %s was published, but task.json projection failed; do not retry blindly: %w", checkpointID, err)
	}
	if err := mutationLease.Release(); err != nil {
		return fmt.Errorf("release task mutation lock: %w", err)
	}
	mutationLocked = false
	indexPath := filepath.Join(workspace, manifest.Artifacts.Index)

	var indexed []string
	factIndexed := false
	if opts.Index {
		indexed, err = captureTaskArtifacts(cmd, repoRoot, []taskCaptureRequest{
			{
				Path:   indexPath,
				Title:  "Task " + taskID + " preflight",
				Status: taskArtifactStatus(manifest.Status, manifest.Decision),
			},
			{
				Path:   checkpointPath,
				Title:  "Task " + taskID + " checkpoint " + opts.Stage,
				Status: taskArtifactStatus(opts.Stage, opts.Decision),
			},
		})
		if err != nil {
			return fmt.Errorf("task checkpoint %s files were written at %s, but index capture failed; do not retry blindly: %w", checkpointID, workspace, err)
		}
		if err := indexTaskCheckpointFact(cmd.Context(), repoRoot, manifest, record, checkpointPath, checkpointJSONPath, workspace, now); err != nil {
			return fmt.Errorf("task checkpoint %s files were written at %s, but checkpoint fact indexing failed; do not retry blindly: %w", checkpointID, workspace, err)
		}
		factIndexed = true
	}
	threadProjection, threadWarning := refreshCheckpointThreadProjection(repoRoot, workspace, manifest)

	out := taskCheckpointOutput{
		TaskID:             taskID,
		Series:             defaultTaskSeries(manifest.Series),
		Slice:              selectedSlice.ID,
		CheckpointID:       checkpointID,
		Stage:              opts.Stage,
		Decision:           opts.Decision,
		CheckpointPath:     checkpointPath,
		CheckpointJSONPath: checkpointJSONPath,
		ResultPath:         resultPath,
		IndexedPaths:       indexed,
		LearningCount:      len(record.Learnings),
		FactIndexed:        factIndexed,
		TestEvidenceCount:  len(record.Evidence.TestCommands),
		DurableRecord:      record.DurableRecord,
		DurableArtifacts:   record.DurableArtifacts,
		ThreadProjection:   threadProjection,
		ThreadWarning:      threadWarning,
	}
	if record.Evidence.GitDiff != nil {
		out.GitDiffFiles = record.Evidence.GitDiff.ChangedFiles
	}
	if opts.AsJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Recorded checkpoint: %s\n", checkpointPath)
	fmt.Fprintf(cmd.OutOrStdout(), "Structured checkpoint: %s\n", checkpointJSONPath)
	fmt.Fprintf(cmd.OutOrStdout(), "Updated result: %s\n", resultPath)
	if len(indexed) > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "Indexed: %s\n", strings.Join(indexed, ", "))
	}
	if threadWarning != "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "Thread projection warning: checkpoint is durable; projection refresh was deferred (%s)\n", threadWarning)
	}
	return nil
}

func refreshCheckpointThreadProjection(repoRoot, taskWorkspace string, manifest taskManifest) (string, string) {
	var location threadOwnerLocation
	if strings.TrimSpace(manifest.ParentChange) != "" {
		resolved, err := linkedWorkspaceThreadOwnerLocation(manifest)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "has no thread definition") {
				return "", ""
			}
			return "deferred", err.Error()
		}
		location = resolved
	} else {
		location = repoThreadOwnerLocation(repoRoot, taskWorkspace, manifest)
		if _, err := os.Stat(location.DefinitionPath); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", ""
			}
			return "deferred", err.Error()
		}
	}
	if warning := refreshThreadProjection(location); warning != "" {
		return "deferred", warning
	}
	return "refreshed", ""
}

func runTaskCheckpointDraft(cmd *cobra.Command, taskID, repoRoot, workspace string, manifest taskManifest, selectedSlice taskSliceArtifact, opts taskCheckpointOptions, now time.Time) error {
	checkpointID := taskCheckpointDraftID(selectedSlice.ID, opts.Stage)
	checkpointRel, checkpointJSONRel := taskCheckpointDraftRelPaths(selectedSlice.ID, opts.Stage)
	checkpointPathHint := filepath.Join(workspace, filepath.FromSlash(checkpointRel))
	checkpointJSONPathHint := filepath.Join(workspace, filepath.FromSlash(checkpointJSONRel))
	record := buildTaskCheckpointRecord(manifest, opts, selectedSlice, checkpointID, now, repoRoot)
	checkpointMarkdown := renderTaskCheckpoint(manifest, selectedSlice, opts, now, checkpointID, checkpointJSONRel)
	resultAppend := renderTaskCheckpointResultAppend(checkpointPathHint, checkpointJSONPathHint, workspace, selectedSlice, opts, now)
	out := taskCheckpointDraftOutput{
		TaskID:               taskID,
		Series:               defaultTaskSeries(manifest.Series),
		Slice:                selectedSlice.ID,
		Stage:                opts.Stage,
		Decision:             opts.Decision,
		Draft:                true,
		Mutates:              false,
		CheckpointID:         checkpointID,
		CheckpointPathHint:   checkpointRel,
		CheckpointJSONHint:   checkpointJSONRel,
		ResultPath:           filepath.Join(workspace, selectedSlice.Result),
		CheckpointMarkdown:   checkpointMarkdown,
		CheckpointRecord:     record,
		ResultAppendMarkdown: resultAppend,
		LearningCount:        len(record.Learnings),
		TestEvidenceCount:    len(record.Evidence.TestCommands),
	}
	if record.Evidence.GitDiff != nil {
		out.GitDiffFiles = record.Evidence.GitDiff.ChangedFiles
	}
	if opts.AsJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	writeTaskCheckpointDraftHuman(cmd.OutOrStdout(), out)
	return nil
}

func checkpointTargetFromOptions(opts taskCheckpointOptions) (string, error) {
	target := strings.TrimSpace(opts.Target)
	slice := strings.TrimSpace(opts.Slice)
	if target != "" && slice != "" && !strings.EqualFold(target, slice) {
		return "", fmt.Errorf("use either --target or --slice for checkpoint target, not both")
	}
	if target != "" {
		return target, nil
	}
	return slice, nil
}

// taskCheckpointStdinToken is the --description/--note value that means "read
// all of stdin".
const taskCheckpointStdinToken = "-"

const taskCheckpointDescriptionFlagUsage = `What changed or was learned; use - to read all of stdin
PowerShell here-string:
  @'
  line one
  line two
  '@ | ds task checkpoint <task> --target <id> --description -
bash heredoc:
  ds task checkpoint <task> --target <id> --description - <<'EOF'
  line one
  line two
  EOF`

// resolveTaskCheckpointTextInputs resolves the free-text checkpoint fields that
// may come from stdin or a file. Each field accepts exactly one source, and at
// most one field may consume stdin per invocation.
func resolveTaskCheckpointTextInputs(cmd *cobra.Command, opts taskCheckpointOptions) (taskCheckpointOptions, error) {
	stdinOwner := ""

	description, err := resolveTaskCheckpointTextInput(cmd, opts.Description, opts.DescriptionFile, "--description", "--description-file", &stdinOwner)
	if err != nil {
		return opts, err
	}
	note, err := resolveTaskCheckpointTextInput(cmd, opts.Note, opts.NoteFile, "--note", "--note-file", &stdinOwner)
	if err != nil {
		return opts, err
	}
	opts.Description = description
	opts.DescriptionFile = ""
	opts.Note = note
	opts.NoteFile = ""
	return opts, nil
}

func resolveTaskCheckpointTextInput(cmd *cobra.Command, value, file, valueFlag, fileFlag string, stdinOwner *string) (string, error) {
	file = strings.TrimSpace(file)
	if file != "" {
		if strings.TrimSpace(value) != "" {
			return "", fmt.Errorf("use either %s or %s for the checkpoint text, not both", valueFlag, fileFlag)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("read %s %s: %w", fileFlag, file, err)
		}
		text := normalizeTaskCheckpointText(string(data))
		if strings.TrimSpace(text) == "" {
			return "", fmt.Errorf("%s %s is empty; write the text into the file or drop the flag", fileFlag, file)
		}
		return text, nil
	}
	if strings.TrimSpace(value) != taskCheckpointStdinToken {
		return normalizeTaskCheckpointText(value), nil
	}
	if *stdinOwner != "" {
		return "", fmt.Errorf("stdin already consumed by %s", *stdinOwner)
	}
	*stdinOwner = valueFlag
	data, err := io.ReadAll(cmd.InOrStdin())
	if err != nil {
		return "", fmt.Errorf("read %s from stdin: %w", valueFlag, err)
	}
	text := normalizeTaskCheckpointText(string(data))
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("%s - read empty stdin; pipe text or use %s <path>", valueFlag, fileFlag)
	}
	return text, nil
}

// normalizeTaskCheckpointText normalizes CRLF line endings to LF and trims at
// most one trailing newline so a PowerShell here-string and a bash heredoc
// produce byte-identical stored text. Interior newlines are preserved.
func normalizeTaskCheckpointText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.TrimSuffix(text, "\n")
}

func normalizeTaskCheckpointOptions(opts taskCheckpointOptions) taskCheckpointOptions {
	opts.Resources = normalizeList(opts.Resources)
	opts.FilesRead = normalizePathList(opts.FilesRead)
	opts.FilesEdited = normalizePathList(opts.FilesEdited)
	opts.TestsRead = normalizePathList(opts.TestsRead)
	opts.TestsRun = normalizeList(opts.TestsRun)
	opts.RunLogs = normalizeList(opts.RunLogs)
	opts.MissedFiles = normalizePathList(opts.MissedFiles)
	opts.NoiseFiles = normalizePathList(opts.NoiseFiles)
	opts.Tasks = normalizeList(opts.Tasks)
	opts.Learnings = normalizeList(opts.Learnings)
	opts.NextTarget = strings.TrimSpace(opts.NextTarget)
	opts.NextDecision = strings.TrimSpace(opts.NextDecision)
	opts.DurableRecord = strings.ToLower(strings.TrimSpace(opts.DurableRecord))
	opts.DurableArtifacts = normalizePathList(opts.DurableArtifacts)
	opts.Supersedes = normalizeList(opts.Supersedes)
	if opts.GitDiffMax <= 0 {
		opts.GitDiffMax = 12000
	}
	if opts.TestMax <= 0 {
		opts.TestMax = 12000
	}
	return opts
}

func captureTaskCheckpointRunLogs(repoRoot string, opts taskCheckpointOptions) (taskCheckpointOptions, error) {
	for _, path := range opts.RunLogs {
		evidence, err := readTaskRunLogEvidence(repoRoot, path, opts.TestMax)
		if err != nil {
			return opts, err
		}
		opts.runLogEvidence = append(opts.runLogEvidence, evidence)
		opts.TestsRun = appendUniqueValues(opts.TestsRun, evidence.Command)
	}
	return opts, nil
}

func captureTaskCheckpointGitEvidence(repoRoot string, opts taskCheckpointOptions) taskCheckpointOptions {
	if !opts.GitDiff && !opts.FromGit {
		return opts
	}
	gitDiff := collectTaskGitDiffEvidence(repoRoot, opts.GitDiffMax)
	opts.gitEvidence = &gitDiff
	if opts.FromGit {
		opts.FilesEdited = appendNormalizedUnique(opts.FilesEdited, gitDiff.ChangedFiles...)
	}
	return opts
}

// taskCheckpointClock is the time source for checkpoint writes. Tests pin it to
// reproduce same-second checkpoints from parallel slices.
var taskCheckpointClock = time.Now

func taskCheckpointDraftID(target, stage string) string {
	parts := []string{
		"draft",
		sanitizeTaskFilename(target),
		sanitizeTaskFilename(stage),
	}
	var kept []string
	for _, part := range parts {
		part = strings.Trim(part, "-")
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "_")
}

func taskCheckpointDraftRelPaths(target, stage string) (string, string) {
	stem := taskCheckpointStem("<timestamp>", target, stage)
	return filepath.ToSlash(filepath.Join("checkpoints", stem+".md")), filepath.ToSlash(filepath.Join("checkpoints", stem+".json"))
}

// taskCheckpointStem names checkpoint files <timestamp>-<target>-<stage>. The
// target keeps same-second checkpoints of different slices, written on separate
// branches or worktrees, from adding the same path. Readers never parse these
// names: they glob checkpoints/*.json and trust the record, so legacy
// <timestamp>-<stage> files written by ds <= 1.5.0 keep working.
func taskCheckpointStem(timestamp, target, stage string) string {
	stageSlug := sanitizeTaskFilename(stage)
	if stageSlug == "" {
		stageSlug = "checkpoint"
	}
	parts := []string{timestamp}
	if targetSlug := sanitizeTaskFilename(target); targetSlug != "" {
		parts = append(parts, targetSlug)
	}
	return strings.Join(append(parts, stageSlug), "-")
}

// taskManifestForSliceCheckpointWrite keeps a slice checkpoint's task.json
// write confined to that slice's entry. The task-level updated_at is left as it
// was on disk, so parallel branches that checkpoint different slices edit
// disjoint lines and git can merge them. Readers still see the latest time:
// lifecycle reconciliation raises updated_at to the newest checkpoint event.
func taskManifestForSliceCheckpointWrite(manifest taskManifest, targetID, persistedUpdatedAt string) taskManifest {
	if strings.TrimSpace(targetID) == "" || isTaskSeriesTarget(manifest, targetID) {
		return manifest
	}
	for _, slice := range manifest.Artifacts.Slices {
		if strings.EqualFold(slice.ID, targetID) {
			manifest.UpdatedAt = persistedUpdatedAt
			return manifest
		}
	}
	return manifest
}

func taskCheckpointID(target, stage string, now time.Time) string {
	parts := []string{
		"cp",
		now.Format("20060102T150405Z"),
		sanitizeTaskFilename(target),
		sanitizeTaskFilename(stage),
	}
	var kept []string
	for _, part := range parts {
		part = strings.Trim(part, "-")
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "_")
}

func nextTaskCheckpointPaths(dir, stem string) (string, string, string, error) {
	for i := 0; i < 1000; i++ {
		candidateStem := stem
		if i > 0 {
			candidateStem = fmt.Sprintf("%s-%d", stem, i+1)
		}
		checkpointPath := filepath.Join(dir, candidateStem+".md")
		checkpointJSONPath := filepath.Join(dir, candidateStem+".json")
		if _, err := os.Stat(checkpointPath); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", "", err
		}
		if _, err := os.Stat(checkpointJSONPath); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", "", err
		}
		return candidateStem, checkpointPath, checkpointJSONPath, nil
	}
	return "", "", "", fmt.Errorf("could not allocate checkpoint path for %s", stem)
}

func taskCheckpointParentSlice(slice taskSliceArtifact) string {
	if strings.TrimSpace(slice.ParentID) != "" {
		return slice.ParentID
	}
	return slice.ID
}

func taskCheckpointIteration(slice taskSliceArtifact) string {
	if strings.TrimSpace(slice.ParentID) != "" || strings.Contains(slice.ID, "-") {
		return slice.ID
	}
	return ""
}

func applyTaskTargetState(manifest *taskManifest, targetID, stage, decision string, now time.Time) {
	stage = strings.TrimSpace(stage)
	decision = strings.TrimSpace(decision)
	timestamp := now.Format(time.RFC3339)
	if targetID == "" || isTaskSeriesTarget(*manifest, targetID) {
		if stage != "" {
			manifest.Status = stage
		}
		manifest.Decision = decision
		manifest.UpdatedAt = timestamp
		return
	}
	for i := range manifest.Artifacts.Slices {
		if !strings.EqualFold(manifest.Artifacts.Slices[i].ID, targetID) {
			continue
		}
		if stage != "" {
			manifest.Artifacts.Slices[i].Stage = stage
		}
		manifest.Artifacts.Slices[i].Decision = decision
		manifest.Artifacts.Slices[i].UpdatedAt = timestamp
		manifest.UpdatedAt = timestamp
		return
	}
	manifest.UpdatedAt = timestamp
}

func applyTaskTargetCheckpointRefs(manifest *taskManifest, targetID, checkpointID, checkpoint, checkpointJSON string) {
	checkpointID = strings.TrimSpace(checkpointID)
	checkpoint = strings.TrimSpace(checkpoint)
	checkpointJSON = strings.TrimSpace(checkpointJSON)
	if checkpointID == "" && checkpoint == "" && checkpointJSON == "" {
		return
	}
	if targetID == "" || isTaskSeriesTarget(*manifest, targetID) {
		manifest.LatestCheckpointID = checkpointID
		manifest.LatestCheckpoint = checkpoint
		manifest.LatestCheckpointJSON = checkpointJSON
		return
	}
	for i := range manifest.Artifacts.Slices {
		if !strings.EqualFold(manifest.Artifacts.Slices[i].ID, targetID) {
			continue
		}
		manifest.Artifacts.Slices[i].LatestCheckpointID = checkpointID
		manifest.Artifacts.Slices[i].LatestCheckpoint = checkpoint
		manifest.Artifacts.Slices[i].LatestCheckpointJSON = checkpointJSON
		return
	}
}

func isTaskSeriesTarget(manifest taskManifest, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	series := defaultTaskSeries(manifest.Series)
	return strings.EqualFold(target, series) ||
		strings.EqualFold(target, series+"00") ||
		strings.EqualFold(target, manifest.Artifacts.Index)
}

func taskStageForDecision(decision string) string {
	switch strings.ToLower(strings.TrimSpace(decision)) {
	case "promote", "complete", "completed":
		return "completed"
	case "block", "blocked":
		return "blocked"
	case "split":
		return "split"
	case "supersede", "superseded":
		return "superseded"
	case "cancel", "cancelled":
		return "cancelled"
	case "rollback":
		return "rolled_back"
	default:
		return ""
	}
}

func taskStateForTarget(manifest taskManifest, targetID string) (string, string) {
	if targetID == "" || isTaskSeriesTarget(manifest, targetID) {
		return manifest.Status, manifest.Decision
	}
	for _, slice := range manifest.Artifacts.Slices {
		if strings.EqualFold(slice.ID, targetID) {
			return slice.Stage, slice.Decision
		}
	}
	return "", ""
}

func taskCheckpointCreatedAt(opts taskCheckpointOptions, now time.Time) string {
	if opts.Draft {
		return "<generated-at-checkpoint>"
	}
	return now.Format(time.RFC3339)
}

func taskCheckpointDefaultDescription(opts taskCheckpointOptions) string {
	if opts.Draft {
		return "Draft checkpoint generated by `ds task checkpoint --draft`; no files were written."
	}
	return "Checkpoint generated by `ds task checkpoint`."
}

func buildTaskCheckpointRecord(manifest taskManifest, opts taskCheckpointOptions, slice taskSliceArtifact, checkpointID string, now time.Time, repoRoot string) taskCheckpointRecord {
	goal := strings.TrimSpace(opts.Goal)
	if goal == "" {
		goal = fmt.Sprintf("Record progress for `%s`.", manifest.Query)
	}
	description := strings.TrimSpace(opts.Description)
	if description == "" {
		description = taskCheckpointDefaultDescription(opts)
	}
	actual := taskCheckpointActualContext{
		FilesRead:   opts.FilesRead,
		FilesEdited: opts.FilesEdited,
		TestsRead:   opts.TestsRead,
		TestsRun:    opts.TestsRun,
	}
	feedback := taskPredictedContextFeedback{
		RelevantFound:       taskCheckpointRelevantFound(manifest, actual),
		CriticalMissed:      opts.MissedFiles,
		DistractingIncluded: opts.NoiseFiles,
	}
	record := taskCheckpointRecord{
		SchemaVersion:            taskCheckpointSchemaVersion,
		EventKind:                taskCheckpointEventKind,
		CheckpointID:             checkpointID,
		SupersedesCheckpointIDs:  append([]string(nil), opts.Supersedes...),
		TaskID:                   manifest.TaskID,
		WorkspaceID:              manifest.WorkspaceID,
		WorkspaceRoot:            manifest.WorkspaceRoot,
		ParentChange:             manifest.ParentChange,
		RepoAlias:                manifest.RepoAlias,
		Target:                   slice.ID,
		Series:                   defaultTaskSeries(manifest.Series),
		Query:                    manifest.Query,
		Slice:                    slice.ID,
		SliceTitle:               slice.Title,
		ParentSlice:              taskCheckpointParentSlice(slice),
		Iteration:                taskCheckpointIteration(slice),
		Stage:                    opts.Stage,
		Decision:                 opts.Decision,
		CreatedAt:                taskCheckpointCreatedAt(opts, now),
		Goal:                     goal,
		Description:              description,
		Note:                     strings.TrimSpace(opts.Note),
		Resources:                appendUniqueValues(taskCheckpointResourcePaths(manifest, slice), opts.Resources...),
		FilesRead:                opts.FilesRead,
		FilesEdited:              opts.FilesEdited,
		TestsRead:                opts.TestsRead,
		TestsRun:                 opts.TestsRun,
		MissedFiles:              opts.MissedFiles,
		NoiseFiles:               opts.NoiseFiles,
		Tasks:                    opts.Tasks,
		ActualContext:            actual,
		PredictedContextFeedback: feedback,
		Learnings:                parseTaskCheckpointLearnings(opts.Learnings),
		Next: taskCheckpointNextRecommendation{
			RecommendedTarget:   opts.NextTarget,
			RecommendedDecision: opts.NextDecision,
		},
		DurableRecord:    opts.DurableRecord,
		DurableArtifacts: opts.DurableArtifacts,
	}
	record.Evidence.PlanRefs = appendUniqueValues(nil, record.Resources...)
	if opts.gitEvidence != nil {
		record.Evidence.GitDiff = opts.gitEvidence
		record.Evidence.GitDiffPaths = appendNormalizedUnique(record.Evidence.GitDiffPaths, opts.gitEvidence.ChangedFiles...)
	} else if opts.GitDiff || opts.FromGit {
		gitDiff := collectTaskGitDiffEvidence(repoRoot, opts.GitDiffMax)
		record.Evidence.GitDiff = &gitDiff
		record.Evidence.GitDiffPaths = appendNormalizedUnique(record.Evidence.GitDiffPaths, gitDiff.ChangedFiles...)
	}
	record.Evidence.TestCommands = append(record.Evidence.TestCommands, opts.runLogEvidence...)
	if opts.TestOutput {
		for _, command := range opts.TestsRun {
			record.Evidence.TestCommands = append(record.Evidence.TestCommands, runTaskCommandEvidence(repoRoot, command, opts.TestMax))
		}
	}
	return record
}

func taskCheckpointRelevantFound(manifest taskManifest, actual taskCheckpointActualContext) []string {
	predicted := appendNormalizedUnique(nil, predictedFilePaths(manifest.Predicted.PrimaryFiles)...)
	predicted = appendNormalizedUnique(predicted, predictedFilePaths(manifest.Predicted.Tests)...)
	predicted = appendNormalizedUnique(predicted, predictedFilePaths(manifest.Predicted.DocsPlansConfig)...)
	predicted = appendNormalizedUnique(predicted, predictedFilePaths(manifest.Predicted.SupportingContext)...)
	actualPaths := appendNormalizedUnique(nil, actual.FilesRead...)
	actualPaths = appendNormalizedUnique(actualPaths, actual.FilesEdited...)
	actualPaths = appendNormalizedUnique(actualPaths, actual.TestsRead...)
	var found []string
	for _, path := range actualPaths {
		if containsPath(predicted, path) {
			found = appendNormalizedUnique(found, path)
		}
	}
	return found
}

func parseTaskCheckpointLearnings(values []string) []taskCheckpointLearning {
	var out []taskCheckpointLearning
	for _, raw := range values {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		parts := strings.Split(raw, "|")
		var learning taskCheckpointLearning
		if len(parts) > 1 {
			learning.LearningType = strings.TrimSpace(parts[0])
			learning.Summary = strings.TrimSpace(parts[1])
			if len(parts) > 2 {
				learning.Confidence = strings.TrimSpace(parts[2])
			}
			if len(parts) > 3 {
				learning.AppliesTo = strings.TrimSpace(parts[3])
			}
			if len(parts) > 4 {
				learning.EvidenceRefs = normalizePathList(strings.Split(parts[4], ","))
			}
		} else if typ, summary, ok := strings.Cut(raw, ":"); ok {
			learning.LearningType = strings.TrimSpace(typ)
			learning.Summary = strings.TrimSpace(summary)
		} else {
			learning.LearningType = "workflow_friction"
			learning.Summary = raw
		}
		if learning.LearningType == "" {
			learning.LearningType = "workflow_friction"
		}
		if learning.Summary == "" {
			continue
		}
		if learning.Confidence == "" {
			learning.Confidence = "medium"
		}
		out = append(out, learning)
	}
	return out
}

func normalizeTaskCheckpointRecord(record *taskCheckpointRecord) {
	if record == nil {
		return
	}
	record.EventKind = strings.ToLower(strings.TrimSpace(record.EventKind))
	record.SupersedesCheckpointIDs = normalizeList(record.SupersedesCheckpointIDs)
	if record.Target == "" {
		record.Target = record.Slice
	}
	if record.Slice == "" {
		record.Slice = record.Target
	}
	if record.ParentSlice == "" {
		record.ParentSlice = record.Slice
	}
	if len(record.ActualContext.FilesRead)+len(record.ActualContext.FilesEdited)+len(record.ActualContext.TestsRead)+len(record.ActualContext.TestsRun) == 0 {
		record.ActualContext = taskCheckpointActualContext{
			FilesRead:   record.FilesRead,
			FilesEdited: record.FilesEdited,
			TestsRead:   record.TestsRead,
			TestsRun:    record.TestsRun,
		}
	}
	record.FilesRead = appendNormalizedUnique(record.FilesRead, record.ActualContext.FilesRead...)
	record.FilesEdited = appendNormalizedUnique(record.FilesEdited, record.ActualContext.FilesEdited...)
	record.TestsRead = appendNormalizedUnique(record.TestsRead, record.ActualContext.TestsRead...)
	record.TestsRun = appendUniqueValues(record.TestsRun, record.ActualContext.TestsRun...)
	if len(record.PredictedContextFeedback.CriticalMissed)+len(record.PredictedContextFeedback.DistractingIncluded) == 0 {
		record.PredictedContextFeedback.CriticalMissed = record.MissedFiles
		record.PredictedContextFeedback.DistractingIncluded = record.NoiseFiles
	}
	record.MissedFiles = appendNormalizedUnique(record.MissedFiles, record.PredictedContextFeedback.CriticalMissed...)
	record.NoiseFiles = appendNormalizedUnique(record.NoiseFiles, record.PredictedContextFeedback.DistractingIncluded...)
	if record.Evidence.GitDiff != nil {
		record.Evidence.GitDiffPaths = appendNormalizedUnique(record.Evidence.GitDiffPaths, record.Evidence.GitDiff.ChangedFiles...)
	}
	if len(record.Evidence.PlanRefs) == 0 {
		record.Evidence.PlanRefs = appendUniqueValues(nil, record.Resources...)
	}
}

func parseTaskCheckpointCreatedAt(createdAt string) time.Time {
	if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(createdAt)); err == nil {
		return parsed
	}
	return time.Unix(0, 0).UTC()
}

func indexTaskCheckpointFact(ctx context.Context, repoRoot string, manifest taskManifest, record taskCheckpointRecord, checkpointPath, checkpointJSONPath, workspace string, now time.Time) error {
	dbPath, err := config.DBPath()
	if err != nil {
		return fmt.Errorf("resolve db: %w", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, autoIndexDeadline)
	defer cancel()
	lease, err := store.AcquireIndexWriter(waitCtx, dbPath, nil)
	if err != nil {
		return indexOperationError("task checkpoint writer wait", autoIndexDeadlineLabel, err)
	}
	defer func() { _ = lease.Release() }()
	db, err := openDBAtPathWithWriterLease(waitCtx, dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	repoID, err := ensureTaskFactRepoContext(waitCtx, db, repoRoot, now.Format(time.RFC3339))
	if err != nil {
		return err
	}
	actualJSON, err := marshalTaskFactJSON(record.ActualContext, "{}")
	if err != nil {
		return err
	}
	feedbackJSON, err := marshalTaskFactJSON(record.PredictedContextFeedback, "{}")
	if err != nil {
		return err
	}
	evidenceJSON, err := marshalTaskFactJSON(record.Evidence, "{}")
	if err != nil {
		return err
	}
	learningsJSON, err := marshalTaskFactJSON(record.Learnings, "[]")
	if err != nil {
		return err
	}
	nextJSON, err := marshalTaskFactJSON(record.Next, "{}")
	if err != nil {
		return err
	}
	return db.UpsertTaskCheckpointFact(store.TaskCheckpointFact{
		RepoID:             repoID,
		TaskID:             manifest.TaskID,
		CheckpointID:       record.CheckpointID,
		Target:             firstNonEmptyTaskString(record.Target, record.Slice),
		Series:             defaultTaskSeries(record.Series),
		Stage:              record.Stage,
		Decision:           record.Decision,
		CheckpointPath:     taskRelativePath(workspace, checkpointPath),
		CheckpointJSONPath: taskRelativePath(workspace, checkpointJSONPath),
		CreatedAt:          record.CreatedAt,
		ActualContextJSON:  actualJSON,
		FeedbackJSON:       feedbackJSON,
		EvidenceJSON:       evidenceJSON,
		LearningsJSON:      learningsJSON,
		NextJSON:           nextJSON,
		IndexedAt:          now.Format(time.RFC3339),
	})
}

func ensureTaskFactRepo(db *store.DB, repoRoot, now string) (string, error) {
	return ensureTaskFactRepoContext(context.Background(), db, repoRoot, now)
}

func ensureTaskFactRepoContext(ctx context.Context, db *store.DB, repoRoot, now string) (string, error) {
	ids := idgen.NewFactory()
	info := repo.DetectIdentityContext(ctx, repoRoot)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(info.RootPath) == "" {
		info.RootPath = repoRoot
	}
	return db.ResolveRepo(store.RepositoryIdentity{
		RootPath:      info.RootPath,
		RemoteURL:     info.RemoteURL,
		RootCommit:    info.RootCommit,
		GitIdentity:   info.GitIdentity,
		CurrentBranch: info.CurrentBranch,
	}, ids.NewWithPrefix("repo_"), now)
}

func marshalTaskFactJSON(value any, fallback string) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	text := string(data)
	if text == "null" || text == "" {
		return fallback, nil
	}
	return text, nil
}

func writeTaskCheckpointRecord(path string, record taskCheckpointRecord) error {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := writeNewAtomicFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write checkpoint JSON: %w", err)
	}
	return nil
}

func readTaskRunLogEvidence(repoRoot, path string, maxBytes int) (taskCommandRunEvidence, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return taskCommandRunEvidence{}, fmt.Errorf("run log path is empty")
	}
	readPath := path
	if !filepath.IsAbs(readPath) {
		readPath = filepath.Join(repoRoot, filepath.FromSlash(path))
	}
	data, err := os.ReadFile(readPath)
	if err != nil {
		return taskCommandRunEvidence{}, fmt.Errorf("read run log %s: %w", path, err)
	}
	command, exitCode, timedOut, errorText, output := parseTaskRunLog(string(data), path)
	output, truncated := boundedText(output, maxBytes)
	return taskCommandRunEvidence{
		Command:   command,
		Source:    filepath.ToSlash(path),
		ExitCode:  exitCode,
		Output:    output,
		MaxBytes:  maxBytes,
		Truncated: truncated,
		TimedOut:  timedOut,
		Error:     errorText,
	}, nil
}

func parseTaskRunLog(body, source string) (string, int, bool, string, string) {
	var command string
	var output []string
	exitCode := 0
	timedOut := false
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if command == "" {
			switch {
			case strings.HasPrefix(trimmed, "$ "):
				command = strings.TrimSpace(strings.TrimPrefix(trimmed, "$ "))
				continue
			case strings.HasPrefix(trimmed, "> "):
				command = strings.TrimSpace(strings.TrimPrefix(trimmed, "> "))
				continue
			case strings.HasPrefix(strings.ToLower(trimmed), "ps> "):
				command = strings.TrimSpace(trimmed[4:])
				continue
			}
		}
		if key, value, ok := taskRunLogMetadata(trimmed); ok {
			switch key {
			case "command":
				if command == "" {
					command = value
				}
				continue
			case "exit_code", "exit code":
				if parsed, err := strconv.Atoi(value); err == nil {
					exitCode = parsed
					continue
				}
			case "timed_out", "timed out":
				timedOut = strings.EqualFold(value, "true") || value == "1" || strings.EqualFold(value, "yes")
				continue
			}
		}
		output = append(output, line)
	}
	if command == "" {
		command = filepath.Base(filepath.FromSlash(source))
	}
	return command, exitCode, timedOut, "", strings.TrimSpace(strings.Join(output, "\n"))
}

func taskRunLogMetadata(line string) (string, string, bool) {
	key, value, ok := strings.Cut(line, ":")
	if !ok {
		return "", "", false
	}
	key = strings.ToLower(strings.TrimSpace(key))
	value = strings.TrimSpace(value)
	switch key {
	case "command", "exit_code", "exit code", "timed_out", "timed out":
		return key, value, true
	default:
		return "", "", false
	}
}

func collectTaskGitDiffEvidence(repoRoot string, maxBytes int) taskGitDiffEvidence {
	commandLabel := "git status --short --untracked-files=all; git diff --stat; git diff --name-only; git diff --cached --name-only; git ls-files --others --exclude-standard"
	evidence := taskGitDiffEvidence{
		Command:  commandLabel,
		MaxBytes: maxBytes,
	}
	status, statusTruncated, statusErr := runBoundedGitCommand(repoRoot, maxBytes, "status", "--short", "--untracked-files=all")
	evidence.Status = status
	evidence.Truncated = statusTruncated
	if statusErr != nil {
		evidence.Error = statusErr.Error()
	}
	stat, statTruncated, statErr := runBoundedGitCommand(repoRoot, maxBytes, "diff", "--stat")
	evidence.Stat = stat
	if statTruncated {
		evidence.Truncated = true
	}
	if statErr != nil {
		if evidence.Error == "" {
			evidence.Error = statErr.Error()
		}
	}
	for _, args := range [][]string{
		{"diff", "--name-only"},
		{"diff", "--cached", "--name-only"},
		{"ls-files", "--others", "--exclude-standard"},
	} {
		output, truncated, err := runBoundedGitCommand(repoRoot, maxBytes, args...)
		if truncated {
			evidence.Truncated = true
		}
		if err != nil {
			if evidence.Error == "" {
				evidence.Error = err.Error()
			}
			continue
		}
		evidence.ChangedFiles = appendTaskGitChangedFiles(evidence.ChangedFiles, output)
	}
	return evidence
}

func appendTaskGitChangedFiles(paths []string, output string) []string {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if !isTaskGitChangedFileLine(line) {
			continue
		}
		paths = appendNormalizedUnique(paths, line)
	}
	return paths
}

func isTaskGitChangedFileLine(line string) bool {
	line = strings.TrimSpace(line)
	if line == "" {
		return false
	}
	return !strings.HasPrefix(strings.ToLower(line), "warning:")
}

func runBoundedGitCommand(repoRoot string, maxBytes int, args ...string) (string, bool, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = repoRoot
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	text, truncated := boundedText(stdout.String(), maxBytes)
	if err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = strings.TrimSpace(text)
		}
		if message == "" {
			message = err.Error()
		}
		return text, truncated, errors.New(message)
	}
	return text, truncated, nil
}

func runTaskCommandEvidence(repoRoot, command string, maxBytes int) taskCommandRunEvidence {
	evidence := taskCommandRunEvidence{
		Command:  command,
		ExitCode: 0,
		MaxBytes: maxBytes,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	shell, args := shellCommand(command)
	cmd := exec.CommandContext(ctx, shell, args...)
	cmd.Dir = repoRoot
	output, err := cmd.CombinedOutput()
	evidence.Output, evidence.Truncated = boundedText(string(output), maxBytes)
	if ctx.Err() == context.DeadlineExceeded {
		evidence.TimedOut = true
		evidence.ExitCode = -1
		evidence.Error = ctx.Err().Error()
		return evidence
	}
	if err != nil {
		evidence.Error = err.Error()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			evidence.ExitCode = exitErr.ExitCode()
		} else {
			evidence.ExitCode = -1
		}
	}
	return evidence
}

func shellCommand(command string) (string, []string) {
	if runtime.GOOS == "windows" {
		return "cmd", []string{"/C", command}
	}
	return "sh", []string{"-c", command}
}

func boundedText(text string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(text) <= maxBytes {
		return text, false
	}
	return text[:maxBytes], true
}

func taskRelativePath(base, path string) string {
	rel, err := filepath.Rel(base, path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(rel)
}

func renderTaskCheckpoint(manifest taskManifest, slice taskSliceArtifact, opts taskCheckpointOptions, now time.Time, checkpointID, checkpointJSONRel string) string {
	var b strings.Builder
	fmt.Fprintln(&b, "---")
	fmt.Fprintln(&b, "schema_version: 2")
	fmt.Fprintf(&b, "checkpoint_id: %s\n", yamlScalar(checkpointID))
	fmt.Fprintf(&b, "task_id: %s\n", yamlScalar(manifest.TaskID))
	if link := taskWorkspaceLinkFromManifest(manifest); hasTaskWorkspaceLink(link) {
		if link.WorkspaceID != "" {
			fmt.Fprintf(&b, "workspace_id: %s\n", yamlScalar(link.WorkspaceID))
		}
		if link.WorkspaceRoot != "" {
			fmt.Fprintf(&b, "workspace_root: %s\n", yamlScalar(link.WorkspaceRoot))
		}
		if link.ParentChange != "" {
			fmt.Fprintf(&b, "parent_change: %s\n", yamlScalar(link.ParentChange))
		}
		if link.RepoAlias != "" {
			fmt.Fprintf(&b, "repo_alias: %s\n", yamlScalar(link.RepoAlias))
		}
	}
	fmt.Fprintf(&b, "series: %s\n", yamlScalar(defaultTaskSeries(manifest.Series)))
	if slice.ID != "" {
		fmt.Fprintf(&b, "target: %s\n", yamlScalar(slice.ID))
		fmt.Fprintf(&b, "slice: %s\n", yamlScalar(slice.ID))
		fmt.Fprintf(&b, "parent_slice: %s\n", yamlScalar(taskCheckpointParentSlice(slice)))
		if iteration := taskCheckpointIteration(slice); iteration != "" {
			fmt.Fprintf(&b, "iteration: %s\n", yamlScalar(iteration))
		}
	}
	fmt.Fprintf(&b, "stage: %s\n", yamlScalar(opts.Stage))
	if strings.TrimSpace(opts.Decision) != "" {
		fmt.Fprintf(&b, "decision: %s\n", yamlScalar(opts.Decision))
	}
	fmt.Fprintf(&b, "created_at: %s\n", yamlScalar(taskCheckpointCreatedAt(opts, now)))
	fmt.Fprintf(&b, "checkpoint_json: %s\n", yamlScalar(checkpointJSONRel))
	fmt.Fprintln(&b, "---")
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, "# Task %s Checkpoint\n\n", manifest.TaskID)
	fmt.Fprintln(&b, "## Goal")
	if strings.TrimSpace(opts.Goal) != "" {
		fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(opts.Goal))
	} else {
		fmt.Fprintf(&b, "Record progress for `%s`.\n\n", manifest.Query)
	}
	fmt.Fprintln(&b, "## Description")
	if strings.TrimSpace(opts.Description) != "" {
		fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(opts.Description))
	} else {
		fmt.Fprintln(&b, taskCheckpointDefaultDescription(opts))
		fmt.Fprintln(&b)
	}
	fmt.Fprintln(&b, "## Resources")
	for _, resource := range taskCheckpointResourcePaths(manifest, slice) {
		fmt.Fprintf(&b, "- `%s`\n", resource)
	}
	for _, resource := range normalizeList(opts.Resources) {
		fmt.Fprintf(&b, "- `%s`\n", resource)
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Note")
	fmt.Fprintf(&b, "%s\n\n", emptyAsDash(opts.Note))
	fmt.Fprintln(&b, "## Structured Evidence")
	fmt.Fprintf(&b, "- Checkpoint ID: `%s`\n", checkpointID)
	fmt.Fprintf(&b, "- `%s`\n\n", checkpointJSONRel)
	writeMarkdownList(&b, "Files Actually Read", opts.FilesRead)
	writeMarkdownList(&b, "Files Actually Edited", opts.FilesEdited)
	writeMarkdownList(&b, "Tests Actually Read", opts.TestsRead)
	writeMarkdownList(&b, "Tests Actually Run", opts.TestsRun)
	writeMarkdownList(&b, "Critical Files DevSpecs Missed", opts.MissedFiles)
	writeMarkdownList(&b, "Distracting Files DevSpecs Included", opts.NoiseFiles)
	writeTaskCheckpointDurabilityReview(&b, opts)
	writeTaskCheckpointCompletionContract(&b, slice, opts)
	fmt.Fprintln(&b, "## Success Criteria")
	fmt.Fprintln(&b, "- [ ] Checkpoint records actual context used.")
	fmt.Fprintln(&b, "- [ ] Misses and noise are explicit when observed.")
	fmt.Fprintln(&b, "- [ ] Decision gate is recorded.")
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Tasks")
	if len(opts.Tasks) == 0 {
		fmt.Fprintln(&b, "- [ ] Update the next slice if needed.")
	} else {
		for _, task := range normalizeList(opts.Tasks) {
			fmt.Fprintf(&b, "- [ ] %s\n", task)
		}
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Decision Gates")
	fmt.Fprintln(&b, "- Promote")
	fmt.Fprintln(&b, "- Improve")
	fmt.Fprintln(&b, "- Rework")
	fmt.Fprintln(&b, "- Rollback")
	fmt.Fprintln(&b, "- Block")
	return b.String()
}

func writeTaskCheckpointCompletionContract(b *strings.Builder, slice taskSliceArtifact, opts taskCheckpointOptions) {
	fmt.Fprintln(b, "## Completion Contract")
	fmt.Fprintf(b, "- Attempted slice: `%s` - %s\n", slice.ID, slice.Title)
	fmt.Fprintf(b, "- Gate tested: %s\n", emptyAsDash(opts.Decision))
	writeTaskCheckpointMarkdownField(b, "What changed", taskCheckpointChangeSummary(opts))
	fmt.Fprintf(b, "- Evidence for decision: %s\n", taskCheckpointEvidenceSummary(opts))
	fmt.Fprintf(b, "- What remains: %s\n", taskCheckpointRemainingSummary(opts))
	fmt.Fprintf(b, "- Next iteration: %s\n", taskCheckpointNextSummary(slice, opts))
	fmt.Fprintln(b)
}

func writeTaskCheckpointDurabilityReview(b *strings.Builder, opts taskCheckpointOptions) {
	if opts.DurableRecord == "" {
		return
	}
	fmt.Fprintln(b, "## Durable Record Review")
	fmt.Fprintf(b, "- Disposition: `%s`\n", opts.DurableRecord)
	if len(opts.DurableArtifacts) == 0 {
		fmt.Fprintln(b, "- Artifacts: -")
	} else {
		fmt.Fprintln(b, "- Artifacts:")
		for _, artifact := range opts.DurableArtifacts {
			fmt.Fprintf(b, "  - `%s`\n", artifact)
		}
	}
	if opts.DurableRecord == "deferred" {
		fmt.Fprintf(b, "- Deferred target: `%s`\n", opts.NextTarget)
	}
	fmt.Fprintln(b)
}

func taskCheckpointChangeSummary(opts taskCheckpointOptions) string {
	if text := strings.TrimSpace(opts.Description); text != "" {
		return text
	}
	if text := strings.TrimSpace(opts.Note); text != "" {
		return text
	}
	if len(opts.Tasks) > 0 {
		return strings.Join(normalizeList(opts.Tasks), "; ")
	}
	return "-"
}

func taskCheckpointEvidenceSummary(opts taskCheckpointOptions) string {
	var parts []string
	if len(opts.FilesRead) > 0 {
		parts = append(parts, fmt.Sprintf("%d file(s) read", len(opts.FilesRead)))
	}
	if len(opts.FilesEdited) > 0 {
		parts = append(parts, fmt.Sprintf("%d file(s) edited", len(opts.FilesEdited)))
	}
	if len(opts.TestsRun) > 0 {
		parts = append(parts, fmt.Sprintf("%d test command(s)", len(opts.TestsRun)))
	}
	if len(opts.MissedFiles) > 0 {
		parts = append(parts, fmt.Sprintf("%d missed file(s)", len(opts.MissedFiles)))
	}
	if len(opts.NoiseFiles) > 0 {
		parts = append(parts, fmt.Sprintf("%d noise file(s)", len(opts.NoiseFiles)))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, "; ")
}

func taskCheckpointRemainingSummary(opts taskCheckpointOptions) string {
	var parts []string
	if opts.NextTarget != "" {
		parts = append(parts, "next target "+opts.NextTarget)
	}
	if opts.NextDecision != "" {
		parts = append(parts, "next decision "+opts.NextDecision)
	}
	if len(opts.MissedFiles) > 0 {
		parts = append(parts, "resolve missed files")
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, "; ")
}

func taskCheckpointNextSummary(slice taskSliceArtifact, opts taskCheckpointOptions) string {
	if opts.NextTarget != "" || opts.NextDecision != "" {
		target := emptyAsDash(opts.NextTarget)
		decision := emptyAsDash(opts.NextDecision)
		return fmt.Sprintf("%s with decision %s", target, decision)
	}
	switch strings.ToLower(strings.TrimSpace(opts.Decision)) {
	case "promote":
		return "promote to the next slice"
	case "improve":
		return fmt.Sprintf("create or run an improvement iteration such as %s-1", slice.ID)
	case "rework":
		return "rework this slice before promoting"
	case "rollback":
		return "rollback the attempted change"
	case "block", "blocked":
		return "block until the missing input is resolved"
	default:
		return "-"
	}
}

func yamlScalar(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "\"\""
	}
	if strings.ContainsAny(value, " \t:") {
		escaped := strings.ReplaceAll(value, "\\", "\\\\")
		escaped = strings.ReplaceAll(escaped, "\"", "\\\"")
		return "\"" + escaped + "\""
	}
	return value
}

func renderTaskCheckpointResultAppend(checkpointPath, checkpointJSONPath, workspace string, slice taskSliceArtifact, opts taskCheckpointOptions, now time.Time) string {
	rel, err := filepath.Rel(workspace, checkpointPath)
	if err != nil {
		rel = checkpointPath
	}
	rel = filepath.ToSlash(rel)
	jsonRel := taskRelativePath(workspace, checkpointJSONPath)
	var b strings.Builder
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "### Checkpoint")
	fmt.Fprintf(&b, "- Created At: %s\n", taskCheckpointCreatedAt(opts, now))
	fmt.Fprintf(&b, "- Stage: %s\n", opts.Stage)
	fmt.Fprintf(&b, "- Decision: %s\n", emptyAsDash(opts.Decision))
	fmt.Fprintf(&b, "- Source: `%s`\n", rel)
	fmt.Fprintf(&b, "- Structured Evidence: `%s`\n", jsonRel)
	if strings.TrimSpace(opts.Note) != "" {
		writeTaskCheckpointMarkdownField(&b, "Note", strings.TrimSpace(opts.Note))
	}
	writeTaskCheckpointMarkdownField(&b, "What changed", taskCheckpointChangeSummary(opts))
	fmt.Fprintf(&b, "- Evidence for decision: %s\n", taskCheckpointEvidenceSummary(opts))
	fmt.Fprintf(&b, "- What remains: %s\n", taskCheckpointRemainingSummary(opts))
	fmt.Fprintf(&b, "- Next iteration: %s\n", taskCheckpointNextSummary(slice, opts))
	writeIndentedResultList(&b, "Files read", opts.FilesRead)
	writeIndentedResultList(&b, "Files edited", opts.FilesEdited)
	writeIndentedResultList(&b, "Tests read", opts.TestsRead)
	writeIndentedResultList(&b, "Tests run", opts.TestsRun)
	writeIndentedResultList(&b, "Missed files", opts.MissedFiles)
	writeIndentedResultList(&b, "Noise files", opts.NoiseFiles)
	if opts.DurableRecord != "" {
		fmt.Fprintf(&b, "- Durable record: %s\n", opts.DurableRecord)
		writeIndentedResultList(&b, "Durable artifacts", opts.DurableArtifacts)
	}
	return b.String()
}

func appendTaskCheckpointToResult(resultPath, checkpointPath, checkpointJSONPath, workspace string, slice taskSliceArtifact, opts taskCheckpointOptions, now time.Time) error {
	if err := ensureTaskCheckpointHistorySection(resultPath); err != nil {
		return err
	}
	return appendFile(resultPath, renderTaskCheckpointResultAppend(checkpointPath, checkpointJSONPath, workspace, slice, opts, now))
}

func ensureTaskCheckpointHistorySection(path string) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return os.WriteFile(path, []byte("## Checkpoint History\n"), 0o644)
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	before := string(data)
	after := ensureTaskCheckpointHistoryMarkdown(before)
	if after == before {
		return nil
	}
	if err := os.WriteFile(path, []byte(after), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func ensureTaskCheckpointHistoryMarkdown(body string) string {
	if hasMarkdownHeading(body, "## Checkpoint History") {
		return body
	}
	if strings.TrimSpace(body) == "" {
		return "## Checkpoint History\n"
	}
	if updated, ok := replaceMarkdownSection(body, "## Checkpoints", "## Checkpoint History\n"); ok {
		return updated
	}
	return strings.TrimRight(body, "\n") + "\n\n## Checkpoint History\n"
}

func replaceMarkdownSection(body, heading, replacement string) (string, bool) {
	start := markdownHeadingIndex(body, heading)
	if start < 0 {
		return body, false
	}
	afterHeading := start + len(heading)
	if afterHeading == len(body) {
		return body[:start] + replacement, true
	}
	lineEnd := strings.IndexByte(body[afterHeading:], '\n')
	if lineEnd < 0 {
		return body[:start] + replacement, true
	}
	sectionStart := afterHeading + lineEnd + 1
	end := len(body)
	if next := strings.Index(body[sectionStart:], "\n## "); next >= 0 {
		end = sectionStart + next + 1
	}
	return body[:start] + replacement + body[end:], true
}

func hasMarkdownHeading(body, heading string) bool {
	return markdownHeadingIndex(body, heading) >= 0
}

func markdownHeadingIndex(body, heading string) int {
	if body == heading || strings.HasPrefix(body, heading+"\n") || strings.HasPrefix(body, heading+"\r\n") {
		return 0
	}
	searchFrom := 0
	for {
		idx := strings.Index(body[searchFrom:], "\n"+heading)
		if idx < 0 {
			return -1
		}
		start := searchFrom + idx + 1
		after := start + len(heading)
		if after == len(body) || body[after] == '\n' || body[after] == '\r' {
			return start
		}
		searchFrom = after
	}
}

func writeTaskCheckpointMarkdownField(b *strings.Builder, label, value string) {
	if !strings.Contains(value, "\n") {
		fmt.Fprintf(b, "- %s: %s\n", label, value)
		return
	}
	fmt.Fprintf(b, "- %s:\n\n", label)
	// Keep paragraphs, lists, and fenced blocks inside their parent list item.
	for _, line := range strings.Split(value, "\n") {
		if line == "" {
			fmt.Fprintln(b)
		} else {
			fmt.Fprintf(b, "  %s\n", line)
		}
	}
}

func writeIndentedResultList(b *strings.Builder, label string, values []string) {
	values = normalizeList(values)
	if len(values) == 0 {
		return
	}
	fmt.Fprintf(b, "- %s:\n", label)
	for _, value := range values {
		fmt.Fprintf(b, "  - `%s`\n", value)
	}
}

func writeMarkdownList(b *strings.Builder, title string, values []string) {
	fmt.Fprintf(b, "## %s\n", title)
	values = normalizeList(values)
	if len(values) == 0 {
		fmt.Fprintln(b, "-")
		fmt.Fprintln(b)
		return
	}
	for _, value := range values {
		fmt.Fprintf(b, "- `%s`\n", value)
	}
	fmt.Fprintln(b)
}

func writeTaskCheckpointDraftHuman(out io.Writer, draft taskCheckpointDraftOutput) {
	fmt.Fprintf(out, "Draft checkpoint for %s %s\n", draft.TaskID, draft.Slice)
	fmt.Fprintln(out, "No files were written. Lifecycle state, result files, and index state are unchanged.")
	fmt.Fprintf(out, "Would write checkpoint: %s\n", draft.CheckpointPathHint)
	fmt.Fprintf(out, "Would write structured checkpoint: %s\n", draft.CheckpointJSONHint)
	fmt.Fprintf(out, "Would append result: %s\n", draft.ResultPath)
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Checkpoint preview:")
	fmt.Fprintln(out, draft.CheckpointMarkdown)
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Result append preview:")
	fmt.Fprint(out, draft.ResultAppendMarkdown)
}

func writeTaskStartHuman(out io.Writer, result taskStartOutput, confidence taskConfidence) error {
	tracked := &taskOutputWriter{out: out}
	out = tracked
	fmt.Fprintf(out, "Created task workspace: %s\n", result.Workspace)
	fmt.Fprintf(out, "Task ID: %s\n", result.TaskID)
	fmt.Fprintf(out, "Series: %s\n", result.Series)
	fmt.Fprintf(out, "Profile: %s\n", result.Profile)
	fmt.Fprintf(out, "%s00: %s\n", defaultTaskSeries(result.Series), result.IndexPath)
	for _, slice := range result.Slices {
		fmt.Fprintf(out, "%s plan: %s\n", slice.ID, slice.PlanPath)
		fmt.Fprintf(out, "%s result: %s\n", slice.ID, slice.ResultPath)
	}
	if len(result.Slices) == 0 {
		series := defaultTaskSeries(result.Series)
		fmt.Fprintf(out, "%s01 plan: %s\n", series, result.FirstSlicePath)
		fmt.Fprintf(out, "%s01 result: %s\n", series, result.ResultPath)
	}
	fmt.Fprintf(out, "Confidence: primary=%s tests=%s completeness=%s noise=%s\n",
		confidence.PrimaryFileConfidence,
		confidence.TestCoverageConfidence,
		confidence.PackCompleteness,
		confidence.NoiseRisk,
	)
	if len(result.RiskCards) > 0 {
		fmt.Fprintf(out, "Risk cards: %d\n", len(result.RiskCards))
		for _, card := range firstTaskRiskCards(result.RiskCards, 3) {
			fmt.Fprintf(out, "  - %s: %s\n", card.Title, card.AgentCheck)
		}
	}
	if len(result.AdvisoryFiles) > 0 {
		fmt.Fprintf(out, "Checkpoint leads: %d\n", len(result.AdvisoryFiles))
		for _, file := range firstTaskAdvisoryFiles(result.AdvisoryFiles, 3) {
			fmt.Fprintf(out, "  - %s: %s\n", file.Path, file.AgentCheck)
		}
	}
	if len(result.FreshnessWarnings) > 0 {
		fmt.Fprintf(out, "Freshness warnings: %d task-related on-disk path(s) were not in the indexed candidate set\n", len(result.FreshnessWarnings))
		for _, warning := range firstTaskFreshnessWarnings(result.FreshnessWarnings, 3) {
			fmt.Fprintf(out, "  - %s", warning.Path)
			if warning.Reason != "" {
				fmt.Fprintf(out, " (%s)", warning.Reason)
			}
			fmt.Fprintln(out)
		}
	}
	if len(result.IndexedPaths) > 0 {
		fmt.Fprintf(out, "Indexed: %s\n", strings.Join(result.IndexedPaths, ", "))
	}
	return tracked.err
}

func writeTaskQuickStartHuman(out io.Writer, result taskStartOutput, confidence taskConfidence) error {
	tracked := &taskOutputWriter{out: out}
	out = tracked
	target := defaultTaskSeries(result.Series) + "01"
	planPath := result.FirstSlicePath
	resultPath := result.ResultPath
	if len(result.Slices) > 0 {
		target = result.Slices[0].ID
		planPath = result.Slices[0].PlanPath
		resultPath = result.Slices[0].ResultPath
	}
	fmt.Fprintf(out, "Created one-off task: %s\n", result.TaskID)
	fmt.Fprintf(out, "Target: %s\n", target)
	fmt.Fprintf(out, "Plan: %s\n", planPath)
	fmt.Fprintf(out, "Result: %s\n", resultPath)
	fmt.Fprintf(out, "Confidence: primary=%s tests=%s completeness=%s\n",
		confidence.PrimaryFileConfidence,
		confidence.TestCoverageConfidence,
		confidence.PackCompleteness,
	)
	if len(result.PrimaryFiles) > 0 {
		fmt.Fprintf(out, "Packed source: %s\n", strings.Join(firstStrings(result.PrimaryFiles, 3), ", "))
	}
	if len(result.TestFiles) > 0 {
		fmt.Fprintf(out, "Packed tests: %s\n", strings.Join(firstStrings(result.TestFiles, 3), ", "))
	}
	if len(result.RiskCards) > 0 {
		fmt.Fprintf(out, "Risk cards: %d\n", len(result.RiskCards))
	}
	if len(result.FreshnessWarnings) > 0 {
		fmt.Fprintf(out, "Freshness warnings: %d informational path(s); run `ds task show %s` for details\n", len(result.FreshnessWarnings), target)
	}
	fmt.Fprintf(out, "\nNext:\n")
	fmt.Fprintf(out, "  ds apply %s --target %s\n", result.TaskID, target)
	fmt.Fprintf(out, "  ds task checkpoint %s --target %s --stage validated --decision promote\n", result.TaskID, target)
	return tracked.err
}

type taskOutputWriter struct {
	out io.Writer
	err error
}

func (w *taskOutputWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.out.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	w.err = err
	return n, err
}

func taskStartOutputError(result taskStartOutput, err error) error {
	return fmt.Errorf("task %s was created at %s, but success output failed: %w", result.TaskID, result.Workspace, err)
}

func firstTaskRiskCards(cards []taskRiskCard, limit int) []taskRiskCard {
	if limit <= 0 || len(cards) <= limit {
		return cards
	}
	return cards[:limit]
}

func firstTaskAdvisoryFiles(files []taskAdvisoryFile, limit int) []taskAdvisoryFile {
	if limit <= 0 || len(files) <= limit {
		return files
	}
	return files[:limit]
}

func firstTaskFreshnessWarnings(warnings []taskFreshnessWarning, limit int) []taskFreshnessWarning {
	if limit <= 0 || len(warnings) <= limit {
		return warnings
	}
	return warnings[:limit]
}

func marshalTaskManifest(manifest taskManifest) ([]byte, error) {
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func writeTaskManifest(path string, manifest taskManifest) error {
	data, err := marshalTaskManifest(manifest)
	if err != nil {
		return err
	}
	if err := writeAtomicFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}
	return nil
}

func readTaskManifest(path string) (taskManifest, error) {
	var manifest taskManifest
	data, err := os.ReadFile(path)
	if err != nil {
		return manifest, fmt.Errorf("read task manifest: %w", err)
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return manifest, fmt.Errorf("parse task manifest: %w", err)
	}
	normalizeTaskManifest(&manifest)
	return manifest, nil
}

func normalizeTaskManifest(manifest *taskManifest) {
	if strings.TrimSpace(manifest.Series) == "" {
		manifest.Series = manifest.Artifacts.Series
	}
	manifest.Series = defaultTaskSeries(manifest.Series)
	if strings.TrimSpace(manifest.Artifacts.Series) == "" {
		manifest.Artifacts.Series = manifest.Series
	}
	if strings.TrimSpace(manifest.Artifacts.Index) == "" {
		manifest.Artifacts.Index = taskSeriesIndexFilename(manifest.Series)
	}
	manifest.Profile = defaultTaskProfile(manifest.Profile)
}

func validateTaskWorkspaceTarget(workspace string, force bool) error {
	info, err := os.Stat(workspace)
	if err == nil {
		if !force {
			return fmt.Errorf("task workspace already exists: %s", workspace)
		}
		if !info.IsDir() {
			return fmt.Errorf("task workspace path is not a directory: %s", workspace)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}

func publishTaskWorkspace(ctx context.Context, workspace string, force bool, files map[string][]byte) error {
	parent := filepath.Dir(workspace)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create task workspace parent: %w", err)
	}
	staging, err := os.MkdirTemp(parent, "."+filepath.Base(workspace)+".staging-*")
	if err != nil {
		return fmt.Errorf("create task workspace staging directory: %w", err)
	}
	defer func() {
		if staging != "" {
			_ = os.RemoveAll(staging)
		}
	}()
	if err := writeTaskWorkspaceFiles(staging, files); err != nil {
		return err
	}
	if err := validateTaskWorkspaceFiles(staging, files); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	backup, err := moveExistingTaskWorkspaceAside(workspace, force)
	if err != nil {
		return err
	}
	if err := os.Rename(staging, workspace); err != nil {
		restoreErr := restoreTaskWorkspaceBackup(workspace, backup)
		return errors.Join(fmt.Errorf("publish staged task workspace: %w", err), restoreErr)
	}
	staging = ""
	if err := validateTaskWorkspaceFiles(workspace, files); err != nil {
		removeErr := os.RemoveAll(workspace)
		restoreErr := restoreTaskWorkspaceBackup(workspace, backup)
		return errors.Join(err, removeErr, restoreErr)
	}
	if backup != "" {
		if err := os.RemoveAll(backup); err != nil {
			return fmt.Errorf("task workspace published, but remove replaced workspace backup: %w", err)
		}
	}
	return nil
}

func writeTaskWorkspaceFiles(workspace string, files map[string][]byte) error {
	for relativePath, body := range files {
		path, err := taskWorkspaceFilePath(workspace, relativePath)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("create task artifact parent %s: %w", relativePath, err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			return fmt.Errorf("write task artifact %s: %w", relativePath, err)
		}
	}
	return nil
}

func validateTaskWorkspaceFiles(workspace string, files map[string][]byte) error {
	for relativePath := range files {
		path, err := taskWorkspaceFilePath(workspace, relativePath)
		if err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("validate task artifact %s: %w", relativePath, err)
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("validate task artifact %s: expected a non-empty regular file", relativePath)
		}
	}
	return nil
}

func taskWorkspaceFilePath(workspace, relativePath string) (string, error) {
	relativePath = filepath.Clean(filepath.FromSlash(strings.TrimSpace(relativePath)))
	if relativePath == "." || filepath.IsAbs(relativePath) || relativePath == ".." || strings.HasPrefix(relativePath, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("invalid task artifact path: %s", relativePath)
	}
	return filepath.Join(workspace, relativePath), nil
}

func moveExistingTaskWorkspaceAside(workspace string, force bool) (string, error) {
	if _, err := os.Stat(workspace); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	if !force {
		return "", fmt.Errorf("task workspace already exists: %s", workspace)
	}
	backup, err := os.MkdirTemp(filepath.Dir(workspace), "."+filepath.Base(workspace)+".backup-*")
	if err != nil {
		return "", fmt.Errorf("reserve task workspace backup: %w", err)
	}
	if err := os.Remove(backup); err != nil {
		return "", fmt.Errorf("prepare task workspace backup: %w", err)
	}
	if err := os.Rename(workspace, backup); err != nil {
		return "", fmt.Errorf("back up existing task workspace: %w", err)
	}
	return backup, nil
}

func restoreTaskWorkspaceBackup(workspace, backup string) error {
	if backup == "" {
		return nil
	}
	if err := os.Rename(backup, workspace); err != nil {
		return fmt.Errorf("restore existing task workspace: %w", err)
	}
	return nil
}

func taskWorkspacePath(repoRoot, baseDir, taskID string) string {
	baseDir = strings.TrimSpace(baseDir)
	if baseDir == "" {
		baseDir = defaultTaskWorkspaceDir
	}
	if filepath.IsAbs(baseDir) {
		return filepath.Join(baseDir, taskID)
	}
	return filepath.Join(repoRoot, filepath.FromSlash(baseDir), taskID)
}

func taskWorkspaceSearchPaths(repoRoot, baseDir, taskID string) []string {
	var paths []string
	for _, parent := range taskWorkspaceSearchParents(repoRoot, baseDir) {
		paths = appendUniqueString(paths, filepath.Join(parent, taskID))
	}
	return paths
}

func taskWorkspaceSearchParents(repoRoot, baseDir string) []string {
	baseDir = strings.TrimSpace(baseDir)
	if baseDir == "" {
		baseDir = defaultTaskWorkspaceDir
	}
	parents := []string{taskWorkspacePath(repoRoot, baseDir, "")}
	if taskWorkspaceShouldSearchLegacy(baseDir) {
		parents = append(parents, taskWorkspacePath(repoRoot, legacyTaskWorkspaceDir, ""))
	}
	return uniqueStrings(parents)
}

func taskWorkspaceShouldSearchLegacy(baseDir string) bool {
	baseDir = strings.Trim(filepath.ToSlash(strings.TrimSpace(baseDir)), "/")
	return baseDir == "" || baseDir == defaultTaskWorkspaceDir
}

func generatedTaskID(query string, now time.Time) string {
	return now.Format("20060102-150405") + "-" + sanitizeTaskFilename(query)
}

func sanitizeTaskFilename(value string) string {
	out := taskFilenameWords(value)
	if len(out) > 48 {
		out = strings.Trim(out[:48], "-")
	}
	return out
}

// taskFilenameWords lowercases value and joins its alphanumeric runs with
// single hyphens. It applies no length budget; callers decide how to cut.
func taskFilenameWords(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var b strings.Builder
	lastDash := false
	for _, r := range value {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "task"
	}
	return out
}

// wordSafeTaskSlug renders value as a hyphenated slug of at most budget
// characters, cutting at the last hyphen at or before the budget so the slug
// never ends mid-word. A first word longer than the budget is cut hard so the
// result is always non-empty.
func wordSafeTaskSlug(value string, budget int) string {
	out := taskFilenameWords(value)
	if budget <= 0 {
		return out
	}
	cut := taskSlugCutIndex(out, budget)
	if cut >= len(out) {
		return out
	}
	head := out[:cut]
	if out[cut] != '-' {
		if idx := strings.LastIndexByte(head, '-'); idx > 0 {
			head = head[:idx]
		}
	}
	head = strings.Trim(head, "-")
	if head == "" {
		head = strings.Trim(out[:cut], "-")
	}
	if head == "" {
		head = "task"
	}
	return head
}

// taskSlugCutIndex returns the byte offset of the budget-th rune in value, or
// len(value) when value is shorter. Cutting there never splits a rune.
func taskSlugCutIndex(value string, budget int) int {
	count := 0
	for i := range value {
		if count == budget {
			return i
		}
		count++
	}
	return len(value)
}

func validateTaskID(taskID string) error {
	if taskID == "" {
		return fmt.Errorf("task id is empty")
	}
	for _, r := range taskID {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' {
			continue
		}
		return fmt.Errorf("task id contains unsupported character %q", r)
	}
	return nil
}

func normalizeTaskSeries(series string) (string, error) {
	series = defaultTaskSeries(series)
	if len(series) > 6 {
		return "", fmt.Errorf("task series %q is too long; use 1-6 letters or digits", series)
	}
	for i, r := range series {
		if i == 0 && !unicode.IsLetter(r) {
			return "", fmt.Errorf("task series %q must start with a letter", series)
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			continue
		}
		return "", fmt.Errorf("task series contains unsupported character %q", r)
	}
	return series, nil
}

func normalizeTaskProfile(profile string) (string, error) {
	profile = strings.ToLower(strings.TrimSpace(profile))
	switch profile {
	case "", "default", "code", "code-change", "code_change", "implementation":
		return taskProfileCodeChange, nil
	case "greenfield", "planning", "plan":
		return taskProfileGreenfield, nil
	default:
		return "", fmt.Errorf("invalid task profile %q; valid values: %s, %s", profile, taskProfileCodeChange, taskProfileGreenfield)
	}
}

func defaultTaskProfile(profile string) string {
	normalized, err := normalizeTaskProfile(profile)
	if err != nil {
		return taskProfileCodeChange
	}
	return normalized
}

func taskProfileIsGreenfield(manifest taskManifest) bool {
	return defaultTaskProfile(manifest.Profile) == taskProfileGreenfield
}

func predictedFilePaths(files []taskPredictedFile) []string {
	var out []string
	for _, file := range files {
		if file.Path != "" {
			out = appendUniqueString(out, file.Path)
		}
	}
	return out
}

func normalizeList(values []string) []string {
	var out []string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			out = append(out, value)
		}
	}
	return out
}

func emptyAsDash(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "-"
	}
	return value
}

func appendFile(path, body string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("append %s: %w", path, err)
	}
	defer f.Close()
	_, err = f.WriteString(body)
	return err
}

type taskSyncArtifactCandidate struct {
	RelPath string
	Kind    string
	Title   string
	Status  string
}

func taskSyncCaptureRequests(workspace string, manifest taskManifest) []taskCaptureRequest {
	var requests []taskCaptureRequest
	seen := map[string]bool{}
	add := func(candidate taskSyncArtifactCandidate) {
		relPath := filepath.ToSlash(strings.TrimSpace(candidate.RelPath))
		if relPath == "" || seen[relPath] {
			return
		}
		path := filepath.Join(workspace, filepath.FromSlash(relPath))
		if _, err := os.Stat(path); err != nil {
			return
		}
		status := candidate.Status
		if status == "" || status == "unknown" {
			status = "implementing"
		}
		requests = append(requests, taskCaptureRequest{
			Path:   path,
			Title:  candidate.Title,
			Status: status,
		})
		seen[relPath] = true
	}

	series := defaultTaskSeries(manifest.Series)
	seriesStatus := taskArtifactStatus(manifest.Status, manifest.Decision)
	add(taskSyncArtifactCandidate{
		RelPath: manifest.Artifacts.Index,
		Kind:    "index",
		Title:   "Task " + manifest.TaskID + " preflight",
		Status:  seriesStatus,
	})
	for _, slice := range taskSyncSlices(manifest) {
		status := taskCaptureStatusForSlice(manifest, slice)
		id := slice.ID
		if id == "" {
			id = series + "01"
		}
		title := strings.TrimSpace(slice.Title)
		if title == "" {
			title = "slice"
		}
		add(taskSyncArtifactCandidate{
			RelPath: slice.Plan,
			Kind:    "plan",
			Title:   "Task " + manifest.TaskID + " " + id + " plan: " + title,
			Status:  status,
		})
		add(taskSyncArtifactCandidate{
			RelPath: slice.Result,
			Kind:    "result",
			Title:   "Task " + manifest.TaskID + " " + id + " result: " + title,
			Status:  status,
		})
	}
	return requests
}

func taskArtifactFreshnessWarnings(workspace string, manifest taskManifest) []taskArtifactFreshness {
	stateTime, stateText, ok := taskManifestFreshnessTime(manifest)
	if !ok {
		return nil
	}
	var warnings []taskArtifactFreshness
	seen := map[string]bool{}
	for _, candidate := range taskFreshnessCandidates(manifest) {
		relPath := filepath.ToSlash(strings.TrimSpace(candidate.RelPath))
		if relPath == "" || seen[relPath] {
			continue
		}
		seen[relPath] = true
		path := filepath.Join(workspace, filepath.FromSlash(relPath))
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			continue
		}
		modified := info.ModTime().UTC()
		if !modified.After(stateTime.Add(2 * time.Second)) {
			continue
		}
		nextCommand := "ds task refresh " + manifest.TaskID
		warnings = append(warnings, taskArtifactFreshness{
			Path:                 relPath,
			Kind:                 candidate.Kind,
			ModifiedAt:           modified.Format(time.RFC3339),
			StateUpdatedAt:       stateText,
			LastTaskStateAt:      stateText,
			TaskJSONState:        "current",
			ArtifactCaptureState: "needs_refresh",
			NextCommand:          nextCommand,
			Reason:               "captured task artifact is newer than task.json's last state/capture timestamp; task.json lifecycle state is still usable; refresh recaptures edited docs without rewriting them",
		})
	}
	return warnings
}

func taskArtifactRefreshes(warnings []taskArtifactFreshness, refreshedAt string) []taskArtifactRefresh {
	if len(warnings) == 0 {
		return nil
	}
	out := make([]taskArtifactRefresh, 0, len(warnings))
	for _, warning := range warnings {
		out = append(out, taskArtifactRefresh{
			Path:                   warning.Path,
			Kind:                   warning.Kind,
			ModifiedAt:             warning.ModifiedAt,
			PreviousStateUpdatedAt: warning.StateUpdatedAt,
			RefreshedAt:            refreshedAt,
			Reason:                 "task artifact recaptured without rewriting authored task docs",
		})
	}
	return out
}

func taskFreshnessCandidates(manifest taskManifest) []taskSyncArtifactCandidate {
	var out []taskSyncArtifactCandidate
	out = append(out, taskSyncArtifactCandidate{RelPath: manifest.Artifacts.Index, Kind: "index"})
	for _, slice := range taskSyncSlices(manifest) {
		out = append(out,
			taskSyncArtifactCandidate{RelPath: slice.Plan, Kind: "plan"},
			taskSyncArtifactCandidate{RelPath: slice.Result, Kind: "result"},
		)
	}
	return out
}

func taskSyncSlices(manifest taskManifest) []taskSliceArtifact {
	if len(manifest.Artifacts.Slices) > 0 {
		return manifest.Artifacts.Slices
	}
	first := firstTaskSliceArtifact(manifest.Artifacts)
	if first.Plan == "" && first.Result == "" {
		return nil
	}
	return []taskSliceArtifact{first}
}

func taskCaptureStatusForSlice(manifest taskManifest, slice taskSliceArtifact) string {
	status := taskArtifactStatus(slice.Stage, slice.Decision)
	if status == "" || status == "unknown" {
		status = taskArtifactStatus(manifest.Status, manifest.Decision)
	}
	if status == "" || status == "unknown" {
		return "implementing"
	}
	return status
}

func taskManifestFreshnessTime(manifest taskManifest) (time.Time, string, bool) {
	value := strings.TrimSpace(manifest.UpdatedAt)
	if value == "" {
		value = strings.TrimSpace(manifest.CreatedAt)
	}
	if value == "" {
		return time.Time{}, "", false
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, "", false
	}
	return parsed.UTC(), value, true
}

type taskCaptureRequest struct {
	Path   string
	Title  string
	Status string
}

func preflightTaskIndexMutation(cmd *cobra.Command) error {
	dbPath, err := config.DBPath()
	if err != nil {
		return taskIndexPreflightError("", err)
	}
	waitCtx, cancel := context.WithTimeout(cmd.Context(), autoIndexDeadline)
	defer cancel()
	lease, err := store.AcquireIndexWriter(waitCtx, dbPath, indexWaitNotice(cmd, "Task index preflight"))
	if err != nil {
		return taskIndexPreflightError(dbPath, indexOperationError("task index preflight writer wait", autoIndexDeadlineLabel, err))
	}
	defer func() { _ = lease.Release() }()
	db, err := openDBAtPathWithWriterLease(waitCtx, dbPath)
	if err != nil {
		return taskIndexPreflightError(dbPath, err)
	}
	if err := db.Close(); err != nil {
		return taskIndexPreflightError(dbPath, fmt.Errorf("close local index: %w", err))
	}
	return nil
}

func taskIndexPreflightError(dbPath string, err error) error {
	executable, executableErr := os.Executable()
	if executableErr != nil {
		executable = "unknown"
	}
	var newer *store.NewerSchemaError
	if errors.As(err, &newer) {
		return fmt.Errorf("cannot safely update task files because the local DevSpecs index is newer than this CLI\nDatabase: %s\nDatabase schema: v%d\nCLI: %s (supports schema v%d)\nExecutable: %s\nRepository files written: no\nRun `ds update` and install a CLI that supports schema v%d. To continue without index capture, rerun with `--index=false`: %w",
			firstNonEmptyTaskString(dbPath, "unknown"), newer.DatabaseVersion, version.Version, newer.SupportedVersion, executable, newer.DatabaseVersion, err)
	}
	return fmt.Errorf("task index preflight failed before repository mutation\nDatabase: %s\nExecutable: %s\nRepository files written: no: %w",
		firstNonEmptyTaskString(dbPath, "unknown"), executable, err)
}

func captureTaskArtifacts(cmd *cobra.Command, repoRoot string, requests []taskCaptureRequest) ([]string, error) {
	origWd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	if err := os.Chdir(repoRoot); err != nil {
		return nil, fmt.Errorf("chdir repo root for capture: %w", err)
	}
	defer os.Chdir(origWd)

	var indexed []string
	for _, request := range requests {
		silent := &cobra.Command{}
		silent.SetContext(cmd.Context())
		silent.SetOut(io.Discard)
		silent.SetErr(io.Discard)
		status := request.Status
		if status == "" {
			status = "implementing"
		}
		if err := runCapture(silent, request.Path, config.KindPlan, request.Title, status, false); err != nil {
			return indexed, fmt.Errorf("index task artifact %s: %w", request.Path, err)
		}
		rel, err := filepath.Rel(repoRoot, request.Path)
		if err != nil {
			rel = request.Path
		}
		indexed = append(indexed, filepath.ToSlash(rel))
	}
	return indexed, nil
}

func taskArtifactStatus(stage, decision string) string {
	stage = strings.ToLower(strings.TrimSpace(stage))
	decision = strings.ToLower(strings.TrimSpace(decision))
	switch {
	case decision == "promote" || decision == "complete" || decision == "completed" || stage == "completed" || stage == "done" || stage == "implemented" || stage == "validated":
		return "implemented"
	case decision == "superseded" || decision == "split" || stage == "superseded" || stage == "split":
		return "superseded"
	case decision == "block" || decision == "blocked" || decision == "cancel" || decision == "cancelled" || decision == "rollback" || stage == "blocked" || stage == "cancelled" || stage == "rolled_back":
		return "rejected"
	case stage == "packed" || stage == "planned" || stage == "started":
		return "implementing"
	default:
		return "unknown"
	}
}

func isAllowedValue(value string, allowed []string) bool {
	for _, item := range allowed {
		if value == item {
			return true
		}
	}
	return false
}

func uniqueStrings(values []string) []string {
	var out []string
	for _, value := range values {
		out = appendUniqueString(out, value)
	}
	return out
}
