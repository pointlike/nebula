//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type suite struct {
	label, pkg, tests string
}

// Pin individual cases. A renamed, skipped or missing case must invalidate
// the qualification even when go test itself exits successfully.
func suites(full bool) []suite {
	s := []suite{
		{"Builds, artifacts and approvals", "benchmarks/qualification", "TestReleaseWorkloads TestReleaseRestore"},
		{"Concurrent jobs and dashboard traffic", "benchmarks/qualification", "TestReleaseTraffic"},
		{"Release access and isolation", "benchmarks/qualification", "TestReleaseAccess"},
		{"Disconnects and uncertain outcomes", "cmd/nebula", "TestRemoteAgentFailures TestInterruptedHost TestCancelDuringReceiptCheck"},
		{"Admission, fairness and backfill", "internal/scheduler", "TestVirtualTimeAndPriorityClasses TestEqualWeightsChargeDominantResources TestBackfillProtectionAgainstHighPriority TestInterleavedPermitsAllowBackfillAcrossTurns"},
		{"Schedule and delivery deduplication", "internal/trigger", "TestAtomicScheduleAndDeliveryFences TestCompletionCreationAtTerminalCommit"},
		{"Artifact staging faults", "internal/artifact", "TestS3StagingFaults TestS3PublicationRace"},
		{"Storage exhaustion and rollback", "internal/history", "TestAppendGroupSQLiteFull TestAppendGroupTransactionFailure"},
		{"Backup and retention faults", "internal/maintenance", "TestBackupWriteENOSPC TestPruneHistoryCommitFailure TestRestoreRejectsDamagedBackupBeforePublishing"},
		{"Scoped resources and live revocation", "internal/dashboard", "TestScopedRunPages TestScopedRunStream TestRunResourceAccess TestEventPageIsolation"},
		{"Execution grants before effects", "internal/orchestration", "TestMissingGrantRejectsBatchBeforeEffects"},
		{"Agent replacement and access changes", "cmd/nebula", "TestFleetRolloutRestart TestDelegatedExecutionAndRevocation TestBindingRotationAndReplay TestHookDeliveryDeduplication"},
	}
	if full {
		s = append(s,
			suite{"Seeded recovery", "internal/orchestration", "TestSeededRecovery"},
			suite{"Workspaces, sources and shutdown", "cmd/nebula", "TestCoordinatorRemoteWorkspace TestSourceIngress TestCoordinatorShutdown TestCoordinatorChildRecovery TestAccessAcrossSignalWakeAndRestart TestStorageAdminAndScheduledRetention TestAgentPoolAccessFence"},
			suite{"Session and service boundaries", "cmd/nebula", "TestBrowserSessionBoundary TestScopedPublicationAndSettings TestDelegatedBindingAccessFence TestManagedTriggerExecution TestInsightsAndMetricsAccess TestRemoteBindingAccess"},
			suite{"Private execution inputs", "internal/local", "TestExecBindingIsolation TestBindingExecFailuresAndLateCancellation TestExtensionRejectsCredentialResults"},
			suite{"Cancellation and recovery grants", "internal/engine", "TestCancellationBeforeAuthorization TestRecoveryRepeatRespectsRevokedScope TestCancelAtRecoveryFiringDrainsSibling"},
			suite{"Rotation and lease cleanup", "internal/secrets", "TestRotationAndNestedMaterialization TestReverseCleanupOnPartialFailureAndCancellation"},
			suite{"Recovery and receipt ownership", "internal/cluster", "TestLiveAdoption TestRecoveryLossFences TestAgentEpochFence TestLiveLossRequiresConfirmation TestLeaseGroupCommitFailure"},
			suite{"Retention and storage recovery", "internal/maintenance", "TestVerifyChildRecoveryAndBackup TestHistoryRetentionAndPins TestHistoryRetirementSurvivesReopenAndSourceRetries TestBackupLateArtifactFailure"},
		)
	}
	return s
}

type event struct {
	Action, Test, Output string
}

var location = regexp.MustCompile(`\b[a-zA-Z0-9_]+\.go:\d+:`)
var measurement = regexp.MustCompile(`^([a-z][a-z0-9_]*)=([^ ]+)$`)

func checkTests(data []byte, required []string, c *check) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	var at string
	var complete bool
	for {
		var e event
		if err := dec.Decode(&e); err == io.EOF {
			break
		} else if err != nil {
			return errors.New("invalid go test JSON")
		}
		switch e.Action {
		case "run":
			at = ""
		case "skip", "fail":
			return errors.New(strings.TrimSpace(e.Action + " " + e.Test + " " + at))
		case "pass":
			if e.Test == "" {
				complete = true
			} else if slices.Contains(required, e.Test) {
				c.Tests = append(c.Tests, e.Test)
			}
		case "output":
			if loc := location.FindString(e.Output); loc != "" {
				at = loc
			}
			if _, text, ok := strings.Cut(e.Output, "metric "); ok {
				readMetrics(text, c.Metrics)
			} else if e.Test == "TestStability" && strings.Contains(e.Output, "resumes=") {
				readMetrics(e.Output, c.Metrics)
				for _, field := range []string{"heap_bytes", "goroutines", "fds", "resume_p95_ms"} {
					v := c.Metrics[field]
					if _, ok := c.Metrics["initial_"+field]; !ok {
						c.Metrics["initial_"+field] = v
						c.Metrics["peak_"+field] = v
					}
					c.Metrics["peak_"+field] = max(v, c.Metrics["peak_"+field])
				}
			}
		}
	}
	for _, name := range required {
		if !slices.Contains(c.Tests, name) {
			return fmt.Errorf("missing required result: %s", name)
		}
	}
	if !complete {
		return errors.New("missing package pass")
	}
	if slices.Contains(required, "TestStability") {
		m := c.Metrics
		if m["cycles"] < 1 || m["resumes"] != 2*m["cycles"] || m["grants"] < 1 || m["heap_bytes"] <= 0 {
			return errors.New("missing or incomplete recovery measurements")
		}
	}
	return nil
}

func readMetrics(text string, dst map[string]float64) {
	for _, field := range strings.Fields(text) {
		m := measurement.FindStringSubmatch(field)
		if m == nil {
			continue
		}
		if n, err := strconv.ParseFloat(m[2], 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			dst[m[1]] = n
		} else if d, err := time.ParseDuration(m[2]); err == nil {
			dst[m[1]+"_ms"] = float64(d) / float64(time.Millisecond)
		}
	}
}
