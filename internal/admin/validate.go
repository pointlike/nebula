package admin

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// ValidID is the shared grammar for project IDs and queue and pool names.
func ValidID(s string) bool { return identifier.MatchString(s) }

const (
	maxJobs        = 1_000_000
	maxCount       = 1<<31 - 1
	maxSafeInteger = 1<<53 - 1 // numbers must round-trip through the SDK
)

// Validate checks a partial declaration. References may point to resources
// already on the coordinator, so existence is checked only after merging.
func Validate(c Config) error {
	for id, q := range c.Queues {
		if !identifier.MatchString(id) || !validDescription(q.Description) {
			return fmt.Errorf("invalid queue name or description for %.100q", id)
		}
		if q.Weight < 1 || q.Weight > maxCount || q.MaxConcurrentRuns < 0 || q.MaxConcurrentRuns > maxCount {
			return fmt.Errorf("queues/%s: expected positive weight and nonnegative maxConcurrentRuns", id)
		}
		if id == "default" && q.Archived {
			return errors.New("cannot archive the default queue")
		}
	}
	for id, p := range c.Pools {
		if !identifier.MatchString(id) || !validDescription(p.Description) {
			return fmt.Errorf("invalid pool name or description for %.100q", id)
		}
		if p.MaxAgents < 0 || p.MaxAgents > maxCount {
			return fmt.Errorf("pools/%s: invalid maxAgents", id)
		}
	}
	for id, p := range c.Projects {
		if !identifier.MatchString(id) {
			return fmt.Errorf("invalid project name %.100q", id)
		}
		if err := defaults(p.DefaultQueue, p.DefaultPriority, "", p.Limits); err != nil {
			return fmt.Errorf("projects/%s: %w", id, err)
		}
		if err := allowList(p.AllowedQueues); err != nil {
			return fmt.Errorf("projects/%s.allowedQueues: %w", id, err)
		}
		if err := allowList(p.AllowedPools); err != nil {
			return fmt.Errorf("projects/%s.allowedPools: %w", id, err)
		}
		if p.DefaultQueue != "" && len(p.AllowedQueues) > 0 && !slices.Contains(p.AllowedQueues, p.DefaultQueue) {
			return fmt.Errorf("projects/%s: defaultQueue must be in allowedQueues", id)
		}
	}
	seen := make(map[Grant]bool, len(c.Grants))
	for i, g := range c.Grants {
		if !validGrant(g) {
			return fmt.Errorf("grants[%d]: invalid subject, role or scope", i)
		}
		if seen[g] {
			return fmt.Errorf("duplicate %s", GrantKey(g))
		}
		seen[g] = true
	}
	if s := c.Settings; s != nil {
		if err := defaults(s.DefaultQueue, s.DefaultPriority, s.DefaultTimeout, Limits{s.MaxParallelism, s.MaxTimeout}); err != nil {
			return fmt.Errorf("settings: %w", err)
		}
		if s.MaxRuns < 0 || s.MaxRuns > maxCount || s.MaxReady < 0 || s.MaxReady > maxCount ||
			s.MaxPendingEvents < 0 || s.MaxPendingEvents > maxCount || s.MaxPendingBytes < 0 || s.MaxPendingBytes > maxSafeInteger {
			return errors.New("settings: invalid maxRuns, maxReady, maxPendingEvents or maxPendingBytes")
		}
		if s.AuditRetentionDays < 0 || s.AuditRetentionDays > 3650 || s.DeliveryRetentionDays < 0 || s.DeliveryRetentionDays > 3650 {
			return errors.New("settings: auditRetentionDays and deliveryRetentionDays must be 1–3650 when specified")
		}
	}
	if r := c.Retention; r != nil {
		if r.KeepLast < 0 || r.KeepLast > maxCount {
			return errors.New("retention: invalid keepLast")
		}
		for name, value := range map[string]string{
			"runs": r.Runs, "logs": r.Logs, "previews": r.Previews,
			"revisions": r.Revisions, "unusedArtifacts": r.UnusedArtifacts,
		} {
			if value == "" {
				continue
			}
			if days, ok := strings.CutSuffix(value, "d"); ok {
				n, err := strconv.ParseUint(days, 10, 32)
				if err != nil {
					return fmt.Errorf("retention.%s: expected whole days", name)
				}
				value = fmt.Sprintf("%dh", n*24)
			}
			if d, err := time.ParseDuration(value); err != nil || d < time.Second {
				return fmt.Errorf("retention.%s: expected a duration of at least 1s", name)
			}
		}
	}
	return nil
}

func validDescription(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func defaults(queue, priority, defaultTimeout string, limits Limits) error {
	if queue != "" && !identifier.MatchString(queue) {
		return errors.New("invalid defaultQueue")
	}
	switch priority {
	case "", "critical", "high", "normal", "low", "idle":
	default:
		return errors.New("invalid defaultPriority")
	}
	if limits.MaxParallelism < 0 || limits.MaxParallelism > maxJobs {
		return errors.New("invalid maxParallelism")
	}
	maximum, ok := timeout(limits.MaxTimeout)
	if !ok {
		return errors.New("invalid maxTimeout")
	}
	d, ok := timeout(defaultTimeout)
	if !ok {
		return errors.New("invalid defaultTimeout")
	}
	if maximum > 0 && d > maximum {
		return errors.New("defaultTimeout exceeds maxTimeout")
	}
	return nil
}

func timeout(s string) (time.Duration, bool) {
	if s == "" {
		return 0, true
	}
	d, err := time.ParseDuration(s)
	return d, err == nil && d >= time.Millisecond && d <= 36500*24*time.Hour
}

func allowList(ids []string) error {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !identifier.MatchString(id) || seen[id] {
			return fmt.Errorf("invalid or duplicate name %.100q", id)
		}
		seen[id] = true
	}
	return nil
}

// Validate the components of the space-delimited key. Account existence and
// authorization rules belong to access. Grants can name offline machines.
func validGrant(g Grant) bool {
	kind, id, _ := strings.Cut(g.Subject, ":")
	if g.Subject != "system:automation" && ((kind != "user" && kind != "service" && kind != "team") ||
		len(id) > 64 || !identifier.MatchString(id)) {
		return false
	}
	switch g.Role {
	case "admin", "viewer", "runner", "operator", "maintainer", "logs", "previews", "artifacts",
		"signal", "publish", "view", "use", "manage":
	default:
		return false
	}
	if kind, id, ok := strings.Cut(g.Scope, ":"); ok {
		return (kind == "pool" || kind == "agent" || (kind == "secret" || kind == "resource") && len(id) <= 64) &&
			identifier.MatchString(id)
	}
	project, pipeline, ok := strings.Cut(g.Scope, "/")
	return g.Scope == "*" || identifier.MatchString(project) && (!ok || identifier.MatchString(pipeline))
}

func references(c Config) error {
	queue := func(key, id string) error {
		if q, ok := c.Queues[id]; !ok || q.Archived {
			return fmt.Errorf("%s: unknown or archived queue %q", key, id)
		}
		return nil
	}
	if err := queue("queues", "default"); err != nil {
		return err
	}
	if s := c.Settings; s != nil && s.DefaultQueue != "" {
		if err := queue("settings.defaultQueue", s.DefaultQueue); err != nil {
			return err
		}
	}
	for id, p := range c.Projects {
		if p.DefaultQueue != "" {
			if err := queue("projects/"+id+".defaultQueue", p.DefaultQueue); err != nil {
				return err
			}
		}
		for _, name := range p.AllowedQueues {
			if err := queue("projects/"+id+".allowedQueues", name); err != nil {
				return err
			}
		}
		for _, name := range p.AllowedPools {
			if pool, ok := c.Pools[name]; !ok || pool.Archived {
				return fmt.Errorf("projects/%s.allowedPools: unknown or archived pool %q", id, name)
			}
		}
	}
	return nil
}
