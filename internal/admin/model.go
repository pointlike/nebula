package admin

import "encoding/json"

// Config is plain data at the SDK/CLI/coordinator boundary. A declaration
// only touches named resources; omission is never an implicit deletion.
type Config struct {
	Queues    map[string]Queue   `json:"queues,omitempty"`
	Pools     map[string]Pool    `json:"pools,omitempty"`
	Projects  map[string]Project `json:"projects,omitempty"`
	Grants    []Grant            `json:"grants,omitempty"`
	Settings  *Settings          `json:"settings,omitempty"`
	Retention *Retention         `json:"retention,omitempty"`
}

type Queue struct {
	Description       string `json:"description,omitempty"`
	Weight            int    `json:"weight"`
	MaxConcurrentRuns int    `json:"maxConcurrentRuns,omitempty"`
	Archived          bool   `json:"archived,omitempty"`
}

type Pool struct {
	Description string `json:"description,omitempty"`
	MaxAgents   int    `json:"maxAgents,omitempty"`
	Archived    bool   `json:"archived,omitempty"`
}

type Limits struct {
	MaxParallelism int    `json:"maxParallelism,omitempty"`
	MaxTimeout     string `json:"maxTimeout,omitempty"`
}

type Project struct {
	DefaultQueue    string   `json:"defaultQueue,omitempty"`
	DefaultPriority string   `json:"defaultPriority,omitempty"`
	AllowedQueues   []string `json:"allowedQueues,omitempty"`
	AllowedPools    []string `json:"allowedPools,omitempty"`
	Limits          Limits   `json:"limits,omitempty"`
}

type Grant struct {
	Subject string `json:"subject"`
	Role    string `json:"role"`
	Scope   string `json:"scope"`
}

type Settings struct {
	MaxRuns               int    `json:"maxRuns,omitempty"`
	MaxReady              int    `json:"maxReady,omitempty"`
	PreemptForCritical    *bool  `json:"preemptForCritical,omitempty"`
	DefaultQueue          string `json:"defaultQueue,omitempty"`
	DefaultPriority       string `json:"defaultPriority,omitempty"`
	DefaultTimeout        string `json:"defaultTimeout,omitempty"`
	MaxParallelism        int    `json:"maxParallelism,omitempty"`
	MaxTimeout            string `json:"maxTimeout,omitempty"`
	AuditRetentionDays    int    `json:"auditRetentionDays,omitempty"`
	DeliveryRetentionDays int    `json:"deliveryRetentionDays,omitempty"`
	MaxPendingEvents      int    `json:"maxPendingEvents,omitempty"`
	MaxPendingBytes       int64  `json:"maxPendingBytes,omitempty"`
}

type Retention struct {
	Runs            string `json:"runs,omitempty"`
	Logs            string `json:"logs,omitempty"`
	Previews        string `json:"previews,omitempty"`
	Revisions       string `json:"revisions,omitempty"`
	UnusedArtifacts string `json:"unusedArtifacts,omitempty"`
	KeepLast        int    `json:"keepLast,omitempty"`
}

type State struct {
	ID      string            `json:"-"` // Persisted installation identity, bound into every plan.
	Version int64             `json:"version"`
	Config  Config            `json:"config"`
	Owners  map[string]string `json:"owners"`
}

type Request struct {
	Config Config   `json:"config"`
	Owner  string   `json:"owner,omitempty"`
	Adopt  bool     `json:"adopt,omitempty"`
	Remove []string `json:"remove,omitempty"`
}

// Edit is the versioned partial declaration accepted from a manual editor.
// Manual edits never take an owner or adopt other resources.
type Edit struct {
	Version int64    `json:"version"`
	Config  Config   `json:"config"`
	Remove  []string `json:"remove,omitempty"`
}

type Change struct {
	Key    string          `json:"key"`
	Action string          `json:"action"`
	Before json.RawMessage `json:"before,omitempty"`
	After  json.RawMessage `json:"after,omitempty"`
}

type Plan struct {
	Version int64    `json:"version"`
	Request Request  `json:"request"`
	Changes []Change `json:"changes"`
	Digest  string   `json:"digest"`
}
