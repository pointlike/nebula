package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"nebula/internal/identity"
)

var cliRevision = regexp.MustCompile(`^[0-9a-f]{64}$`)

var accessUsage = map[string]string{
	"login":           "[URL] [--user NAME] (pipe the token or password on stdin)",
	"logout":          "[URL]",
	"whoami":          "",
	"user":            "list | create NAME [--issuer URL --subject ID] | password NAME | disable NAME | enable NAME (local passwords on stdin)",
	"service-account": "list | create NAME | disable NAME | enable NAME",
	"team":            "list | create TEAM | add TEAM MEMBER | remove TEAM MEMBER",
	"token":           "list | issue [OWNER] [--label LABEL] [--ttl DURATION] | revoke ID",
	"grant":           "SUBJECT ROLE SCOPE",
	"revoke":          "SUBJECT ROLE SCOPE",
	"access":          "list | check ACCOUNT PROJECT/PIPELINE | set SCOPE [--pools LIST] [--agents LIST] [--run-as SERVICE --revision DIGEST] | clear SCOPE",
	"audit":           "[--before ID] [--q TEXT]",
}

func accessCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	if len(args) == 0 {
		return flag.ErrHelp
	}
	op, args := args[0], args[1:]
	usage := fmt.Errorf("usage: nebula %s [--server URL] %s", op, accessUsage[op])
	f := flag.NewFlagSet(op, flag.ContinueOnError)
	f.SetOutput(logs)
	f.Usage = func() {
		fmt.Fprintln(logs, usage)
		f.PrintDefaults()
	}
	var server string
	f.Func("server", "coordinator URL", func(value string) error {
		if value == "" || server != "" {
			return errors.New("expected a single server URL")
		}
		server = value
		return nil
	})
	cmd := op
	var sub string
	switch op {
	case "user", "service-account", "team", "token", "access":
		if err := f.Parse(args); err != nil {
			return err
		}
		sub, args = f.Arg(0), f.Args()
		if len(args) > 0 {
			cmd += " " + sub
			args = args[1:]
		}
	}
	var user, issuer, subject, label, ttl, owner, runAs, revision, q string
	var before int64
	var pools, agents []string
	switch cmd {
	case "login":
		f.StringVar(&user, "user", "", "exchange a local password for a short-lived session")
	case "user create":
		f.StringVar(&issuer, "issuer", "", "external identity issuer")
		f.StringVar(&subject, "subject", "", "subject at that issuer")
	case "token issue", "token create":
		f.StringVar(&owner, "owner", "", "token owner (default: yourself)")
		f.StringVar(&label, "label", "", "token label")
		f.StringVar(&ttl, "ttl", "720h", "token lifetime")
	case "access set":
		f.Func("pools", "comma-separated allowed pools", accessIDs(&pools))
		f.Func("agents", "comma-separated allowed agents", accessIDs(&agents))
		f.StringVar(&runAs, "run-as", "", "execute this pipeline as a service account")
		f.StringVar(&revision, "revision", "", "exact published revision for --run-as")
	case "audit":
		f.Int64Var(&before, "before", 0, "return events before this event ID")
		f.StringVar(&q, "q", "", "search audit events")
	}
	pos, err := accessArgs(f, args)
	if err != nil {
		return err
	}
	if slices.Contains(pos, "") {
		return usage
	}
	if (op == "login" || op == "logout") && len(pos) == 1 && server == "" {
		server, pos = pos[0], nil
	}
	if server == "" {
		server = defaultServer()
	}
	if len(pos) == 0 {
		switch cmd {
		case "login", "logout":
			return updateLogin(ctx, server, op, user, out, logs)
		case "whoami":
			return client(ctx, server, "/api/me", nil, out)
		case "token list":
			return client(ctx, server, "/api/tokens", nil, out)
		case "audit":
			if before < 0 {
				return usage
			}
			query := url.Values{}
			if before != 0 {
				query.Set("before", strconv.FormatInt(before, 10))
			}
			if q != "" {
				query.Set("q", q)
			}
			path := (&url.URL{Path: "/api/audit", RawQuery: query.Encode()}).String()
			return client(ctx, server, path, nil, out)
		case "user list", "team list", "service-account list":
			return listPrincipals(ctx, server, op, out)
		case "access", "access list", "access show":
			return client(ctx, server, "/api/access", nil, out)
		}
	}

	// All writes go through the same endpoint. Send only fields relevant to
	// the selected operation, especially when creating an external identity.
	change := map[string]any{"op": sub}
	switch cmd {
	case "user create", "user password", "user disable", "user enable",
		"service-account create", "service-account disable", "service-account enable", "team create":
		if len(pos) != 1 || (issuer == "") != (subject == "") {
			return usage
		}
		prefix := strings.TrimSuffix(op, "-account") + ":"
		change["name"] = prefix + strings.TrimPrefix(pos[0], prefix)
		if cmd == "team create" {
			change["op"] = "team"
		} else if issuer != "" {
			change["issuer"], change["subject"] = issuer, subject
		} else if cmd == "user create" || cmd == "user password" {
			return setUserPassword(ctx, server, change, out)
		}
	case "team add", "team remove":
		if len(pos) != 2 {
			return usage
		}
		change["team"], change["name"] = "team:"+strings.TrimPrefix(pos[0], "team:"), accountName(pos[1])
	case "grant", "revoke":
		if len(pos) != 3 {
			return usage
		}
		change["op"], change["subject"] = op, accountName(pos[0])
		change["role"], change["scope"] = pos[1], pos[2]
	case "token issue", "token create":
		if len(pos) > 1 || len(pos) == 1 && owner != "" {
			return usage
		}
		if len(pos) == 1 {
			owner = pos[0]
		}
		if d, err := time.ParseDuration(ttl); err != nil || d <= 0 {
			return errors.New("expected a positive --ttl duration such as 720h")
		}
		change["op"], change["ttl"] = "issue", ttl
		if owner != "" {
			change["name"] = accountName(owner)
		}
		if label != "" {
			change["label"] = label
		}
	case "token revoke":
		if len(pos) != 1 {
			return usage
		}
		change["op"], change["id"] = "revoke-token", pos[0]
	case "access check":
		if len(pos) != 2 || !strings.Contains(pos[1], "/") {
			return usage
		}
		query := url.Values{"name": {accountName(pos[0])}, "scope": {pos[1]}}
		return client(ctx, server, "/api/access/effective?"+query.Encode(), nil, out)
	case "access set":
		if len(pos) != 1 || len(pools)+len(agents) == 0 && runAs == "" {
			return usage
		}
		change["op"], change["scope"] = "boundary", pos[0]
		if pools != nil {
			change["pools"] = pools
		}
		if agents != nil {
			change["agents"] = agents
		}
		if runAs != "" || revision != "" {
			if runAs == "" || !strings.Contains(pos[0], "/") || !cliRevision.MatchString(revision) {
				return errors.New("--run-as requires a pipeline and an exact 64-character lowercase hex --revision")
			}
			change["runAs"], change["revision"] = "service:"+strings.TrimPrefix(runAs, "service:"), revision
		}
	case "access clear":
		if len(pos) != 1 {
			return usage
		}
		change["op"], change["scope"] = "clear-boundary", pos[0]
	default:
		return usage
	}
	return client(ctx, server, "/api/access", change, out)
}

// All access flags take values. Permit both "set --pools gpu project" and
// "set project --pools gpu", retaining flag's -x=y and -- handling.
func accessArgs(f *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for len(args) > 0 {
		arg := args[0]
		if arg == "--" {
			return append(pos, args[1:]...), nil
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			pos, args = append(pos, arg), args[1:]
			continue
		}
		n := 1
		if !strings.Contains(arg, "=") && len(args) > 1 {
			n++
		}
		if err := f.Parse(args[:n]); err != nil {
			return nil, err
		}
		args = args[n:]
	}
	return pos, nil
}

func accessIDs(ids *[]string) func(string) error {
	return func(value string) error {
		for id := range strings.SplitSeq(value, ",") {
			if id = strings.TrimSpace(id); id == "" {
				return errors.New("empty name in list")
			}
			*ids = append(*ids, id)
		}
		return nil
	}
}

func accountName(name string) string {
	if strings.Contains(name, ":") {
		return name
	}
	return "user:" + name
}

func listPrincipals(ctx context.Context, server, op string, out io.Writer) error {
	var buf bytes.Buffer
	if err := client(ctx, server, "/api/access", nil, &buf); err != nil {
		return err
	}
	var state struct {
		Accounts []identity.Account
		Teams    []string
	}
	if err := json.Unmarshal(buf.Bytes(), &state); err != nil {
		return err
	}
	if op == "team" {
		return json.NewEncoder(out).Encode(state.Teams)
	}
	prefix := strings.TrimSuffix(op, "-account") + ":"
	return json.NewEncoder(out).Encode(slices.DeleteFunc(state.Accounts, func(a identity.Account) bool {
		return !strings.HasPrefix(a.Name, prefix)
	}))
}

func stdinSecret(kind string) (string, error) {
	if info, err := os.Stdin.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
		return "", fmt.Errorf("pipe the %s on stdin to avoid terminal echo", kind)
	}
	const maxSecret = 8192
	line, err := bufio.NewReader(io.LimitReader(os.Stdin, maxSecret+1)).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if line == "" || len(line) > maxSecret || !utf8.ValidString(line) {
		return "", fmt.Errorf("expected a nonempty %s on stdin (up to %d bytes)", kind, maxSecret)
	}
	return line, nil
}

// Don't print server-controlled bodies or JSON decoding errors while
// exchanging credentials: a server or proxy could echo the submitted secret.
func credentialRequest(ctx context.Context, base, path, token string, body, result any) error {
	resp, err := coordinatorRequest(ctx, base, path, token, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if path == "/auth/logout" && resp.StatusCode == http.StatusUnauthorized {
		return nil // already expired
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s returned HTTP %d", path, resp.StatusCode)
	}
	if result != nil {
		const limit = 1 << 20
		data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || len(data) > limit || json.Unmarshal(data, result) != nil {
			return fmt.Errorf("invalid response from %s", path)
		}
	}
	return nil
}

func setUserPassword(ctx context.Context, server string, change map[string]any, out io.Writer) error {
	base, err := coordinatorURL(server)
	if err != nil {
		return err
	}
	key, err := coordinatorToken(base)
	if err != nil {
		return err
	}
	change["password"], err = stdinSecret("password")
	if err != nil {
		return err
	}
	var ok bool
	if err := credentialRequest(ctx, base, "/api/access", key, change, &ok); err != nil {
		return err
	}
	if !ok {
		return errors.New("coordinator did not confirm the password change")
	}
	return json.NewEncoder(out).Encode(ok)
}

func updateLogin(ctx context.Context, server, op, user string, out, logs io.Writer) error {
	base, err := coordinatorURL(server)
	if err != nil {
		return err
	}
	var next savedLogin
	if op == "login" {
		next, err = verifyLogin(ctx, base, user)
		if err != nil {
			return err
		}
	}
	c, err := loadLogins()
	if err != nil {
		return err
	}
	old, exists := c.Servers[base]
	if op == "login" {
		c.Server, c.Servers[base] = base, next
	} else {
		delete(c.Servers, base)
		if c.Server == base {
			c.Server = ""
		}
	}
	if op == "login" || exists {
		if err := c.save(); err != nil {
			return err
		}
	}
	// Only revoke CLI sessions minted by password login. A personal token
	// may be in use elsewhere; token revoke is the explicit way to retire it.
	if old.Session && old.Token != next.Token {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := credentialRequest(ctx, base, "/auth/logout", old.Token, struct{}{}, nil); err != nil {
			fmt.Fprintln(logs, "removed local session, but could not revoke it:", err)
		}
	}
	if os.Getenv("NEBULA_TOKEN") != "" {
		fmt.Fprintln(logs, "NEBULA_TOKEN still takes precedence over saved credentials")
	}
	return json.NewEncoder(out).Encode(true)
}

func verifyLogin(ctx context.Context, base, user string) (savedLogin, error) {
	kind := "token"
	if user != "" {
		kind = "password"
	}
	secret, err := stdinSecret(kind)
	if err != nil {
		return savedLogin{}, err
	}
	if user != "" {
		body := map[string]any{"name": user, "password": secret, "cli": true}
		var issued struct{ Secret string }
		if err := credentialRequest(ctx, base, "/auth/login", "", body, &issued); err != nil {
			return savedLogin{}, err
		}
		secret = issued.Secret
	}
	if secret == "" || strings.ContainsAny(secret, " \r\n\t") {
		return savedLogin{}, errors.New("expected a bearer token")
	}
	var me struct {
		Name    string
		Managed *bool
	}
	if err := credentialRequest(ctx, base, "/api/me", secret, nil, &me); err != nil {
		return savedLogin{}, err
	}
	if me.Managed != nil && !*me.Managed {
		return savedLogin{}, errors.New("coordinator has authentication disabled")
	}
	if me.Name == "" || user != "" && me.Name != accountName(user) {
		return savedLogin{}, errors.New("coordinator did not confirm the requested identity")
	}
	return savedLogin{Token: secret, Session: user != ""}, nil
}
