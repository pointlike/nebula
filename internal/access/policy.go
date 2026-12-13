package access

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"

	"nebula/internal/binding"
)

type Grant struct {
	Subject string `json:"subject"`
	Role    string `json:"role"`
	Scope   string `json:"scope"`
}

func (g Grant) target() string { return g.Subject + " " + g.Role + " " + g.Scope }

type Member struct {
	Team string `json:"team"`
	Name string `json:"name"`
}

type Boundary struct {
	Scope    string   `json:"scope"`
	Pools    []string `json:"pools"`
	Agents   []string `json:"agents"`
	RunAs    string   `json:"runAs"`
	Revision string   `json:"revision"`
}

// Policy is an immutable snapshot. The exported lists describe stored rules;
// checks use only the indexes built once when the snapshot is loaded.
type Policy struct {
	Teams      []string   `json:"teams"`
	Members    []Member   `json:"members"`
	Grants     []Grant    `json:"grants"`
	Boundaries []Boundary `json:"boundaries"`

	byName  map[string]*principal // present but nil for a disabled account
	byScope map[string]*boundaryRule
	shared  map[string]bool // catalog settings for the optional shared runner

	passwords  map[string]bool
	needsSetup bool
	localAuth  bool
}

type permission uint16

const (
	permView permission = 1 << iota
	permRun
	permOperate
	permMaintain
	permLogs
	permPreviews
	permArtifacts
	permSignal
	permPublish
	permUse
	permManage
	permAdmin
)

var catalogActions = map[string]permission{
	"view": permView, "run": permRun, "operate": permOperate, "maintain": permMaintain,
	"logs": permLogs, "previews": permPreviews, "artifacts": permArtifacts,
	"signal": permSignal, "publish": permPublish,
}

var catalogRoles = map[string]permission{
	"admin":      permAdmin,
	"viewer":     permView,
	"runner":     permView | permRun,
	"operator":   permView | permRun | permOperate,
	"maintainer": permView | permRun | permOperate | permMaintain,
	"logs":       permView | permLogs,
	"previews":   permView | permPreviews,
	"artifacts":  permView | permArtifacts,
	"signal":     permView | permSignal,
	"publish":    permView | permPublish,
}

var agentActions = map[string]permission{"view": permView, "use": permUse, "manage": permManage}

type principal struct {
	teams, projects, pipelines []string
	grants                     []Grant
	global                     permission
	catalog, agents, pools     map[string]permission
	uses                       map[string]bool // exact secret:NAME or resource:NAME
}

func (r *principal) add(g Grant) {
	r.grants = append(r.grants, g)
	if g.Scope == "*" {
		r.global |= catalogRoles[g.Role]
		return
	}
	target, key, rights := &r.catalog, g.Scope, catalogRoles[g.Role]
	if kind, id, ok := strings.Cut(g.Scope, ":"); ok {
		switch kind {
		case "secret", "resource":
			if r.uses == nil {
				r.uses = make(map[string]bool)
			}
			r.uses[g.Scope] = true
			return
		case "pool":
			target = &r.pools
		case "agent":
			target = &r.agents
		}
		key, rights = id, permView|agentActions[g.Role]
	}
	if *target == nil {
		*target = make(map[string]permission)
	}
	(*target)[key] |= rights
}

func (r *principal) indexVisible() {
	if r.global != 0 {
		r.projects = []string{"*"}
		return
	}
	for scope := range r.catalog {
		if strings.Contains(scope, "/") {
			r.pipelines = append(r.pipelines, scope)
		} else {
			r.projects = append(r.projects, scope)
		}
	}
	slices.Sort(r.projects)
	slices.Sort(r.pipelines)
}

func (p *Policy) compile(accounts map[string]bool) error {
	p.needsSetup = len(accounts) == 0
	p.byName = map[string]*principal{"system:admin": {}, "system:runner": {}, "system:automation": {}}
	p.byName["system:admin"].add(Grant{"system:admin", "admin", "*"})
	runner := p.byName["system:runner"]
	runner.add(Grant{"system:runner", "viewer", "*"})
	runner.add(Grant{"system:runner", "logs", "*"})
	runner.add(Grant{"system:runner", "previews", "*"})
	runner.add(Grant{"system:runner", "use", "pool:general"})

	for name, enabled := range accounts {
		kind, id, _ := strings.Cut(name, ":")
		if kind != "user" && kind != "service" || !validSubjectID(id) {
			return errors.New("invalid policy account name")
		}
		var r *principal
		if enabled {
			r = &principal{}
		}
		p.byName[name] = r
	}
	for _, team := range p.Teams {
		if !validTeam(team) {
			return errors.New("invalid team name")
		}
	}
	members := make(map[string][]*principal)
	for _, m := range p.Members {
		if err := p.validateMember(m); err != nil {
			return err
		}
		if r := p.byName[m.Name]; r != nil {
			r.teams = append(r.teams, m.Team)
			members[m.Team] = append(members[m.Team], r)
		}
	}
	for _, g := range p.Grants {
		if err := p.validateGrant(g); err != nil {
			return err
		}
		if r := p.byName[g.Subject]; r != nil {
			r.add(g)
		}
		for _, r := range members[g.Subject] {
			r.add(g)
		}
	}
	for _, r := range p.byName {
		if r != nil {
			r.indexVisible()
		}
	}
	p.byScope = make(map[string]*boundaryRule, len(p.Boundaries))
	for _, b := range p.Boundaries {
		if err := p.validateBoundary(b); err != nil {
			return err
		}
		p.byScope[b.Scope] = &boundaryRule{binding: b.clone(), agents: idSet(b.Agents), pools: idSet(b.Pools)}
	}
	return nil
}

func (p *Policy) Enabled(name string) bool { return p.byName[name] != nil }

// NeedsSetup is true only before the first user or service account exists.
func (p *Policy) NeedsSetup() bool { return p.needsSetup }

// LocalAuth reports whether trusted loopback setup opted into persistent sign-in.
func (p *Policy) LocalAuth() bool { return p.localAuth }

// HasPassword reports whether the account has a local password, even if disabled.
func (p *Policy) HasPassword(name string) bool { return p.passwords[name] }

func (p *Policy) hasPasswordAdmin() bool {
	for name := range p.passwords {
		if p.Admin(name) {
			return true
		}
	}
	return false
}

func (p *Policy) Admin(name string) bool {
	r := p.byName[name]
	return r != nil && r.global&permAdmin != 0
}

// Effective preserves the granting subject, including the team for inherited grants.
func (p *Policy) Effective(name string) (teams []string, grants []Grant) {
	if r := p.byName[name]; r != nil {
		return append([]string{}, r.teams...), append([]Grant{}, r.grants...)
	}
	return []string{}, []Grant{}
}

func (p *Policy) Can(name, action, scope string) bool {
	r := p.byName[name]
	if action == "use" {
		kind, id, _ := strings.Cut(scope, ":")
		return r != nil && (r.uses[scope] || r.global&permAdmin != 0 &&
			(kind == "secret" || kind == "resource") && binding.ValidName(id))
	}
	want := catalogActions[action]
	if r == nil || want == 0 || scope != "*" && !validCatalogScope(scope) {
		return false
	}
	project, _, _ := strings.Cut(scope, "/")
	have := r.global | r.catalog[project] | r.catalog[scope]
	return have&(permAdmin|want) != 0 || name == Runner && want == permRun && p.shared[scope]
}

// BindingUses snapshots the execution principal's logical grants for admission.
// Only administrators have unrestricted (nil) access.
func (p *Policy) BindingUses(name string) map[string]bool {
	if p.Admin(name) {
		return nil
	}
	if r := p.byName[name]; r != nil && len(r.uses) != 0 {
		return maps.Clone(r.uses)
	}
	return map[string]bool{}
}

// Visible returns whole projects (or "*" for all) and fully qualified pipelines.
func (p *Policy) Visible(name string) (projects, pipelines []string) {
	if r := p.byName[name]; r != nil {
		return append([]string{}, r.projects...), append([]string{}, r.pipelines...)
	}
	return []string{}, []string{}
}

func (b Boundary) clone() Boundary {
	b.Pools = slices.Clone(b.Pools)
	b.Agents = slices.Clone(b.Agents)
	return b
}

// Binding looks up exactly one scope. A project never supplies a run identity.
func (p *Policy) Binding(scope string) Boundary {
	if rule := p.byScope[scope]; rule != nil {
		return rule.binding.clone()
	}
	return Boundary{}
}

func (p *Policy) Agent(name, action, agent, pool string) bool {
	r := p.byName[name]
	want := agentActions[action]
	return r != nil && want != 0 && (r.global&permAdmin != 0 || (r.agents[agent]|r.pools[pool])&want != 0)
}

type boundaryRule struct {
	binding       Boundary
	agents, pools map[string]bool
}

func idSet(ids []string) map[string]bool {
	if len(ids) == 0 {
		return nil
	}
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

func (r *boundaryRule) allows(agent, pool string) bool {
	return r == nil || (r.agents == nil || r.agents[agent]) && (r.pools == nil || r.pools[pool])
}

// Allowed checks placement for the execution principal, independently of launch
// permission. Even an administrator must satisfy both levels of restrictions.
func (p *Policy) Allowed(name, scope, agent, pool string) bool {
	if !p.Agent(name, "use", agent, pool) || scope != "*" && !validCatalogScope(scope) {
		return false
	}
	project, _, pipeline := strings.Cut(scope, "/")
	return p.byScope[project].allows(agent, pool) && (!pipeline || p.byScope[scope].allows(agent, pool))
}

// Match project.ValidID without pulling the project compiler into the access
// package or running a regular expression on every placement check.
func validPolicyID(id string) bool {
	if len(id) == 0 || len(id) > 100 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' {
			continue
		}
		if i == 0 || c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func validCatalogScope(scope string) bool {
	project, pipeline, ok := strings.Cut(scope, "/")
	return validPolicyID(project) && (!ok || validPolicyID(pipeline))
}

func validSubjectID(id string) bool { return len(id) <= 64 && validPolicyID(id) }

func validTeam(team string) bool {
	id, ok := strings.CutPrefix(team, "team:")
	return ok && validSubjectID(id)
}

func (p *Policy) hasTeam(team string) bool {
	_, ok := slices.BinarySearch(p.Teams, team)
	return ok
}

func (p *Policy) hasAccount(name string) bool {
	_, ok := p.byName[name]
	return ok && !strings.HasPrefix(name, "system:")
}

func (p *Policy) validateMember(m Member) error {
	if !p.hasTeam(m.Team) || !p.hasAccount(m.Name) {
		return errors.New("expected an existing team and user or service account")
	}
	return nil
}

func (p *Policy) validateGrant(g Grant) error {
	if g.Subject == "system:automation" {
		if g.Role != "use" {
			return errors.New("automation only accepts use grants")
		}
	} else if !p.hasAccount(g.Subject) && !p.hasTeam(g.Subject) {
		return errors.New("unknown or reserved grant subject")
	}
	if kind, id, ok := strings.Cut(g.Scope, ":"); ok {
		if kind == "secret" || kind == "resource" {
			if g.Role != "use" || !binding.ValidName(id) {
				return errors.New("expected use on a named secret or resource")
			}
		} else if kind != "agent" && kind != "pool" || !validPolicyID(id) || agentActions[g.Role] == 0 {
			return errors.New("expected view, use or manage on an agent or pool")
		}
	} else if catalogRoles[g.Role] == 0 || g.Scope != "*" && (g.Role == "admin" || !validCatalogScope(g.Scope)) {
		return errors.New("invalid catalog role or scope; admin requires *")
	}
	return nil
}

var bindingRevision = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (p *Policy) validateBoundary(b Boundary) error {
	if !validCatalogScope(b.Scope) {
		return errors.New("expected a project or pipeline boundary")
	}
	for _, ids := range [][]string{b.Pools, b.Agents} {
		for _, id := range ids {
			if !validPolicyID(id) {
				return errors.New("invalid pool or agent in boundary")
			}
		}
	}
	if b.RunAs != "" || b.Revision != "" {
		if !strings.Contains(b.Scope, "/") || !strings.HasPrefix(b.RunAs, "service:") ||
			!p.hasAccount(b.RunAs) || !bindingRevision.MatchString(b.Revision) {
			return errors.New("runAs requires a pipeline, service account and 64 lowercase hex revision")
		}
	}
	return nil
}
