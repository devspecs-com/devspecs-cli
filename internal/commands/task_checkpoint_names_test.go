package commands

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var checkpointNamesBaseTime = time.Date(2026, 12, 9, 12, 37, 9, 0, time.UTC)

func pinTaskCheckpointClock(t *testing.T, at time.Time) {
	t.Helper()
	previous := taskCheckpointClock
	taskCheckpointClock = func() time.Time { return at }
	t.Cleanup(func() { taskCheckpointClock = previous })
}

func addLifecycleSlice(t *testing.T, title string) {
	t.Helper()
	cmd := NewTaskCmd()
	cmd.SetArgs([]string{"slice", "add", "lifecycle-add-test", title, "--index=false", "--json"})
	cmd.SetOut(&bytes.Buffer{})
	require.NoError(t, cmd.Execute())
}

func runLifecycleCheckpoint(t *testing.T, slice, stage, decision string) taskCheckpointOutput {
	t.Helper()
	cmd := NewTaskCmd()
	cmd.SetArgs([]string{
		"checkpoint", "lifecycle-add-test",
		"--slice", slice,
		"--stage", stage,
		"--decision", decision,
		"--index=false",
		"--json",
	})
	buf := &bytes.Buffer{}
	cmd.SetOut(buf)
	require.NoError(t, cmd.Execute())
	var out taskCheckpointOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &out))
	return out
}

func checkpointFileNames(t *testing.T, workspace string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(workspace, "checkpoints"))
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names
}

func copyTestTree(t *testing.T, src, dst string) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	}))
}

func restoreTestTree(t *testing.T, snapshot, dst string) {
	t.Helper()
	require.NoError(t, os.RemoveAll(dst))
	copyTestTree(t, snapshot, dst)
}

func TestTaskCheckpoint_WhenTwoSlicesCheckpointInSameSecond_WritesDistinctSliceScopedFiles(t *testing.T) {
	// Arrange: two agents in separate worktrees share the task base state.
	fixture := setupLifecycleTask(t)
	addLifecycleSlice(t, "second lifecycle slice")
	snapshot := t.TempDir()
	copyTestTree(t, fixture.Workspace, snapshot)
	pinTaskCheckpointClock(t, checkpointNamesBaseTime)

	// Act: each "worktree" checkpoints its own slice in the same second.
	first := runLifecycleCheckpoint(t, "B01", "implemented", "promote")
	firstNames := checkpointFileNames(t, fixture.Workspace)
	restoreTestTree(t, snapshot, fixture.Workspace)
	second := runLifecycleCheckpoint(t, "B02", "implemented", "promote")
	secondNames := checkpointFileNames(t, fixture.Workspace)

	// Assert
	assert.Equal(t, "20261209-123709-b01-implemented.json", filepath.Base(first.CheckpointJSONPath))
	assert.Equal(t, "20261209-123709-b01-implemented.md", filepath.Base(first.CheckpointPath))
	assert.Equal(t, "20261209-123709-b02-implemented.json", filepath.Base(second.CheckpointJSONPath))
	assert.Equal(t, "20261209-123709-b02-implemented.md", filepath.Base(second.CheckpointPath))
	for _, name := range firstNames {
		assert.NotContains(t, secondNames, name, "parallel slice branches must not add the same checkpoint file")
	}
	assert.NotEqual(t, first.CheckpointID, second.CheckpointID)
}

func TestTaskCheckpoint_WhenSameSliceCheckpointsTwiceInSameSecond_WritesDistinctFiles(t *testing.T) {
	// Arrange
	fixture := setupLifecycleTask(t)
	pinTaskCheckpointClock(t, checkpointNamesBaseTime)

	// Act
	first := runLifecycleCheckpoint(t, "B01", "implemented", "promote")
	second := runLifecycleCheckpoint(t, "B01", "implemented", "promote")

	// Assert
	assert.Equal(t, "20261209-123709-b01-implemented.json", filepath.Base(first.CheckpointJSONPath))
	assert.Equal(t, "20261209-123709-b01-implemented-2.json", filepath.Base(second.CheckpointJSONPath))
	assert.Equal(t, "20261209-123709-b01-implemented-2.md", filepath.Base(second.CheckpointPath))
	assert.NotEqual(t, first.CheckpointID, second.CheckpointID)
	events, err := readTaskCheckpointEvents(fixture.Workspace, "lifecycle-add-test")
	require.NoError(t, err)
	assert.Len(t, events, 2)
}

func TestTaskCheckpoint_WhenLegacyTimestampStageNamesExist_ReadersAcceptBothFormats(t *testing.T) {
	// Arrange: a checkpoint written by ds <= 1.5.0 under the legacy <ts>-<stage> name.
	fixture := setupLifecycleTask(t)
	addLifecycleSlice(t, "second lifecycle slice")
	pinTaskCheckpointClock(t, checkpointNamesBaseTime)
	legacy := runLifecycleCheckpoint(t, "B01", "implemented", "promote")
	checkpointDir := filepath.Join(fixture.Workspace, "checkpoints")
	legacyJSON := filepath.Join(checkpointDir, "20261209-123709-implemented.json")
	legacyMD := filepath.Join(checkpointDir, "20261209-123709-implemented.md")
	require.NoError(t, os.Rename(legacy.CheckpointJSONPath, legacyJSON))
	require.NoError(t, os.Rename(legacy.CheckpointPath, legacyMD))

	// Act: new-format checkpoints land beside the legacy one.
	pinTaskCheckpointClock(t, checkpointNamesBaseTime.Add(time.Minute))
	other := runLifecycleCheckpoint(t, "B02", "implemented", "promote")
	pinTaskCheckpointClock(t, checkpointNamesBaseTime.Add(2*time.Minute))
	followUp := runLifecycleCheckpoint(t, "B01", "validated", "promote")

	// Assert: lifecycle/head derivation reads both formats.
	events, err := readTaskCheckpointEvents(fixture.Workspace, "lifecycle-add-test")
	require.NoError(t, err)
	require.Len(t, events, 3)
	assert.Equal(t, "20261209-123809-b02-implemented.json", filepath.Base(other.CheckpointJSONPath))
	assert.Equal(t, "20261209-123909-b01-validated.json", filepath.Base(followUp.CheckpointJSONPath))

	statusCmd := NewTaskCmd()
	statusCmd.SetArgs([]string{"status", "lifecycle-add-test", "--json"})
	buf := &bytes.Buffer{}
	statusCmd.SetOut(buf)
	require.NoError(t, statusCmd.Execute())
	var status taskStatusOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &status))
	b01 := taskStatusSliceByID(status.Slices, "B01")
	require.NotNil(t, b01)
	assert.Equal(t, "validated", b01.Stage)
	assert.Equal(t, followUp.CheckpointID, b01.LatestCheckpointID)
	b02 := taskStatusSliceByID(status.Slices, "B02")
	require.NotNil(t, b02)
	assert.Equal(t, "implemented", b02.Stage)
	assert.Equal(t, "checkpoints/20261209-123809-b02-implemented.json", b02.LatestCheckpointJSON)

	// Evaluate pairs JSON records with their Markdown projections in both formats.
	_, summary, err := readTaskObservedPathsDetailed(fixture.Workspace)
	require.NoError(t, err)
	assert.Equal(t, 3, summary.JSONRecords)

	// Reconcile still resolves a legacy-named head when it is the latest for its target.
	manifest, err := readTaskManifest(filepath.Join(fixture.Workspace, taskManifestFilename))
	require.NoError(t, err)
	require.NoError(t, os.Remove(followUp.CheckpointJSONPath))
	require.NoError(t, os.Remove(followUp.CheckpointPath))
	reconciled, err := reconcileTaskManifestLifecycle(fixture.Workspace, manifest)
	require.NoError(t, err)
	for _, slice := range reconciled.Artifacts.Slices {
		if slice.ID == "B01" {
			assert.Equal(t, legacy.CheckpointID, slice.LatestCheckpointID)
			assert.Equal(t, "checkpoints/20261209-123709-implemented.json", slice.LatestCheckpointJSON)
			assert.Equal(t, "checkpoints/20261209-123709-implemented.md", slice.LatestCheckpoint)
		}
	}
}

func TestTaskCheckpoint_WhenParallelBranchesCheckpointDifferentSlices_TaskJSONMergesCleanly(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the three-way merge check")
	}
	// Arrange: a task with three slices and some history, as both branches see it.
	fixture := setupLifecycleTask(t)
	addLifecycleSlice(t, "second lifecycle slice")
	addLifecycleSlice(t, "third lifecycle slice")
	pinTaskCheckpointClock(t, checkpointNamesBaseTime.Add(-time.Hour))
	runLifecycleCheckpoint(t, "B03", "implemented", "promote")
	manifestPath := filepath.Join(fixture.Workspace, taskManifestFilename)
	baseBody := mustReadFile(t, manifestPath)
	snapshot := t.TempDir()
	copyTestTree(t, fixture.Workspace, snapshot)

	// Act: branch A checkpoints B01 twice, branch B checkpoints B02 twice, in the same seconds.
	pinTaskCheckpointClock(t, checkpointNamesBaseTime)
	runLifecycleCheckpoint(t, "B01", "implemented", "promote")
	pinTaskCheckpointClock(t, checkpointNamesBaseTime.Add(time.Second))
	runLifecycleCheckpoint(t, "B01", "validated", "promote")
	oursBody := mustReadFile(t, manifestPath)
	restoreTestTree(t, snapshot, fixture.Workspace)
	pinTaskCheckpointClock(t, checkpointNamesBaseTime)
	runLifecycleCheckpoint(t, "B02", "implemented", "promote")
	pinTaskCheckpointClock(t, checkpointNamesBaseTime.Add(time.Second))
	runLifecycleCheckpoint(t, "B02", "validated", "promote")
	theirsBody := mustReadFile(t, manifestPath)

	// Assert: each branch only touched its own slice entry.
	var base, ours, theirs taskManifest
	require.NoError(t, json.Unmarshal([]byte(baseBody), &base))
	require.NoError(t, json.Unmarshal([]byte(oursBody), &ours))
	require.NoError(t, json.Unmarshal([]byte(theirsBody), &theirs))
	assert.Equal(t, base.UpdatedAt, ours.UpdatedAt, "slice checkpoints must not rewrite task-level updated_at")
	assert.Equal(t, base.UpdatedAt, theirs.UpdatedAt, "slice checkpoints must not rewrite task-level updated_at")
	assert.Equal(t, base.Artifacts.Slices[1], ours.Artifacts.Slices[1])
	assert.Equal(t, base.Artifacts.Slices[2], ours.Artifacts.Slices[2])
	assert.Equal(t, base.Artifacts.Slices[0], theirs.Artifacts.Slices[0])
	assert.Equal(t, base.Artifacts.Slices[2], theirs.Artifacts.Slices[2])

	dir := t.TempDir()
	oursPath := filepath.Join(dir, "ours.json")
	basePath := filepath.Join(dir, "base.json")
	theirsPath := filepath.Join(dir, "theirs.json")
	require.NoError(t, os.WriteFile(oursPath, []byte(oursBody), 0o644))
	require.NoError(t, os.WriteFile(basePath, []byte(baseBody), 0o644))
	require.NoError(t, os.WriteFile(theirsPath, []byte(theirsBody), 0o644))
	mergeCmd := exec.Command(git, "merge-file", "-p", oursPath, basePath, theirsPath)
	var merged, stderr bytes.Buffer
	mergeCmd.Stdout = &merged
	mergeCmd.Stderr = &stderr
	mergeErr := mergeCmd.Run()
	require.NoErrorf(t, mergeErr, "task.json did not auto-merge:\n%s\n%s", merged.String(), stderr.String())
	var result taskManifest
	require.NoError(t, json.Unmarshal(merged.Bytes(), &result))
	assert.Equal(t, "validated", result.Artifacts.Slices[0].Stage)
	assert.Equal(t, "validated", result.Artifacts.Slices[1].Stage)
	assert.Equal(t, base.Artifacts.Slices[2], result.Artifacts.Slices[2])
	assert.False(t, strings.Contains(merged.String(), "<<<<<<<"))
}
