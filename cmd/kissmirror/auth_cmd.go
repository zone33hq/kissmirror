package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/admin/authapi"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
)

// The commands of auth spec §7.3: users, service accounts, groups, tokens,
// access, the audit log and the identities as a whole. Like `kissmirror
// admin`, they are clients of the admin socket, which acts as root (§6.6):
// every change goes through the running instance's authz, under its lock,
// and is audited there with via cli. Two read the data directory instead when
// --data is given, so that they work with no instance running: `audit
// verify` and `auth check`, which are what an operator runs when something
// is wrong with it.
//
// # Passwords
//
// A password is never an argument (§7.3): it would be in the shell's history
// and in every process listing. `user create` and `user passwd` read it from
// the terminal without echo, twice, when standard input is one, and from the
// first line of standard input with --password-stdin otherwise. Echo is
// turned off with stty, which every Unix has, because the terminal calls of
// the standard library's syscall package differ by system and
// golang.org/x/term is not a dependency of this module.

func init() {
	register("user", "manage users (list, create, disable, enable, passwd, delete, groups)", runUser)
	register("sa", "manage service accounts (list, create, update, disable, enable, delete, groups)", runSA)
	register("group", "manage groups and their grants (list, create, grant, revoke, admin, members, delete)", runGroup)
	register("token", "manage tokens (list, create, revoke)", runToken)
	register("access", "show a user's, a service account's or a token's rights per repo", runAccess)
	register("audit", "read or verify the audit log", runAudit)
	register("auth", "export, import or check the identities", runAuth)
}

// stdin and stdinIsTerminal are the password's source; the tests replace
// them.
var (
	stdin           io.Reader = os.Stdin
	stdinIsTerminal           = func() bool {
		fi, err := os.Stdin.Stat()
		return err == nil && fi.Mode()&os.ModeCharDevice != 0
	}
)

const socketFlags = `

Flags of every command:
  --admin URL     the instance's admin listener (default: admin_listen from the configuration)
  --config file   the configuration file to read admin_listen from`

const userUsage = `Usage: kissmirror user <command> [flags]

Commands:
  list                           list the users
  create <name>                  create a user with a one-time password (changed at the first sign-in)
  passwd <name>                  reset a user's password to a one-time one
  disable <name>                 disable a user: its tokens fail and its sessions end at once
  enable <name>                  enable a user again
  delete <name>                  delete a user and revoke its tokens
  groups <name> [group...]       set a user's groups (none: no group)

Flags:
  --password-stdin  read the password from the first line of standard input;
                    without it, create and passwd read it from the terminal, without echo` + socketFlags

const saUsage = `Usage: kissmirror sa <command> [flags]

Commands:
  list                           list the service accounts
  create <name>                  create a service account
  update <name>                  set its description and owner
  disable <name>                 disable it: its tokens fail at once
  enable <name>                  enable it again
  delete <name>                  delete it and revoke its tokens
  groups <name> [group...]       set its groups (none: no group)

Flags:
  --description text  what it is for (create, update)
  --owner user        the user responsible for it, shown in lists (create, update)` + socketFlags

const groupUsage = `Usage: kissmirror group <command> [flags]

Commands:
  list                                    list the groups, their grants and their members
  create <name>                           create a group with no grant and no member
  grant <group> <repo|*> <read|write|delete>
                                          set the group's level on a repo, or on every repo
  revoke <group> <repo|*>                 remove that grant
  admin <group> on|off                    give or take the admin right
  members <group> [principal...]          set the members (users and service accounts)
  delete <name>                           delete a group

Flags:
  --description text  what the group is for (create)` + socketFlags

const tokenUsage = `Usage: kissmirror token <command> [flags]

Commands:
  list                       list the tokens
  create <owner>             create a token for a user or a service account; the secret alone
                             is printed on standard output, once
  revoke <id>                revoke a token by its public id

Flags:
  --owner name     only this owner's tokens (list)
  --state state    only the tokens in this state: active, expiring, expired, revoked, unused (list)
  --name text      what the token is for, "gitlab runners" (create)
  --read-only      cap the token at read, whatever its owner may do (create)
  --repos a,b      reach only these repos, never more than the owner, and no admin
                   right (create; default every repo of the owner)
  --expires 90d    how long it lives, in days (create; default auth.token_default_days)` + socketFlags

const accessUsage = `Usage: kissmirror access <user|service-account|token-id> [flags]

Prints the effective rights per repo and the group each comes from.` + socketFlags

const auditUsage = `Usage: kissmirror audit [flags]
       kissmirror audit verify [--since time] [--allow-empty] [--data dir]

Prints the audit log, newest first, one page at a time; verify recomputes the
chain and names the first line that does not follow. A log with no record at
all fails verify, since a wiped log looks like that, unless --allow-empty.

Flags:
  --actor name     only this actor's records
  --action name    only this action; a name ending in "." is a prefix ("token.")
  --result value   only ok, refused or failed
  --since time     from this time: 2026-09-25, 2026-09-25T14:00:00Z, or ago: 90m, 12h, 7d
  --until time     before this time, in the same forms
  --limit n        at most n records (1 to 100, default 100)
  --cursor c       the page after the one that printed this cursor
  --json           one JSON record per line, as the files hold them
  --allow-empty    a log with no record at all is expected (verify)
  --data dir       verify the files of this data directory, with no instance running (verify)` + socketFlags

const authUsage = `Usage: kissmirror auth <command> [flags]

Commands:
  export           write every identity, password and token hashes included, to standard output
  import <file>    load an export into an instance that holds no identity yet
  check            report every identity record that cannot be read

Flags:
  --data dir       check the records of this data directory, with no instance running (check)` + socketFlags

// cli is one run of an identity command: its output, its flags, and the
// socket it talks to.
type cli struct {
	stdout, stderr io.Writer
	fs             *flag.FlagSet
	adminURL       *string
	cfgPath        *string
	usage          string
	ctx            context.Context
}

func newCLI(name, usage string, stdout, stderr io.Writer) *cli {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, usage) }
	c := &cli{stdout: stdout, stderr: stderr, fs: fs, usage: usage, ctx: context.Background()}
	c.adminURL = fs.String("admin", "", "the instance's admin listener")
	c.cfgPath = fs.String("config", "", "configuration file to read admin_listen from")
	return c
}

// parse reads the flags wherever they are among the arguments, as `admin`
// does, and returns the positional ones; false after a usage error, which
// the flag package has already printed.
func (c *cli) parse(args []string) ([]string, bool) {
	var pos []string
	for rest := args; ; {
		if err := c.fs.Parse(rest); err != nil {
			return nil, false
		}
		if c.fs.NArg() == 0 {
			return pos, true
		}
		pos = append(pos, c.fs.Arg(0))
		rest = c.fs.Args()[1:]
	}
}

func (c *cli) usageError() int {
	fmt.Fprintln(c.stderr, c.usage)
	return 2
}

// client is the admin socket's client, from --admin or admin_listen.
func (c *cli) client() (*admin.Client, error) {
	base, err := adminBase(*c.adminURL, *c.cfgPath)
	if err != nil {
		return nil, err
	}
	return &admin.Client{Base: base}, nil
}

// call performs one request of the socket.
func (c *cli) call(method, path string, values url.Values, body, out any) error {
	client, err := c.client()
	if err != nil {
		return err
	}
	return client.Do(c.ctx, method, path, values, body, out)
}

func (c *cli) post(path string, body, out any) error {
	return c.call(http.MethodPost, path, nil, body, out)
}

// finish prints an error and turns it into the exit code.
func (c *cli) finish(err error) int {
	if err == nil {
		return 0
	}
	fmt.Fprintln(c.stderr, "kissmirror:", err)
	return 1
}

// done prints what a change did, on standard error, so that standard output
// carries only what a script captures.
func (c *cli) done(err error, format string, args ...any) int {
	if err != nil {
		return c.finish(err)
	}
	fmt.Fprintf(c.stderr, format+"\n", args...)
	return 0
}

func runUser(args []string, stdout, stderr io.Writer) int {
	c := newCLI("user", userUsage, stdout, stderr)
	fromStdin := c.fs.Bool("password-stdin", false, "read the password from standard input")
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) == 0 {
		return c.usageError()
	}
	sub, rest := pos[0], pos[1:]
	one := func(path, verb string) int {
		if len(rest) != 1 {
			return c.usageError()
		}
		return c.done(c.post(path, authapi.NameRequest{Name: rest[0]}, nil), "user %s %s", rest[0], verb)
	}
	switch sub {
	case "list":
		if len(rest) != 0 {
			return c.usageError()
		}
		var res authapi.UsersResult
		if err := c.call(http.MethodGet, authapi.PathUsers, nil, nil, &res); err != nil {
			return c.finish(err)
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tSTATE\tGROUPS\tPASSWORD SET")
		for _, u := range res.Users {
			state := "enabled"
			switch {
			case u.Disabled:
				state = "disabled"
			case u.MustChange:
				state = "must change password"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", u.Name, state, list(u.Groups), day(u.PasswordChangedAt))
		}
		tw.Flush()
		return 0
	case "create", "passwd":
		if len(rest) != 1 {
			return c.usageError()
		}
		pw, err := readPassword(stderr, rest[0], *fromStdin)
		if err != nil {
			return c.finish(err)
		}
		path, verb := authapi.PathUserCreate, "created; the password must be changed at the first sign-in"
		if sub == "passwd" {
			path, verb = authapi.PathUserPasswd, "has a new one-time password; it must be changed at the next sign-in"
		}
		return c.done(c.post(path, authapi.UserRequest{Name: rest[0], Password: pw}, nil), "user %s %s", rest[0], verb)
	case "disable":
		return one(authapi.PathUserDisable, "disabled")
	case "enable":
		return one(authapi.PathUserEnable, "enabled")
	case "delete":
		return one(authapi.PathUserDelete, "deleted")
	case "groups":
		if len(rest) < 1 {
			return c.usageError()
		}
		return c.done(c.post(authapi.PathUserGroups, authapi.GroupsRequest{Name: rest[0], Groups: nonNil(rest[1:])}, nil),
			"user %s is in: %s", rest[0], list(rest[1:]))
	}
	return c.usageError()
}

// readPassword reads a password from the terminal without echo, twice, or
// from the first line of standard input with --password-stdin. It refuses to
// guess: standard input that is not a terminal is read only when the flag
// says so, so that a script that forgot it fails rather than setting a
// password from whatever was piped in.
func readPassword(stderr io.Writer, name string, fromStdin bool) (string, error) {
	if fromStdin {
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && line != "") {
			return "", errors.New("no password on standard input")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	if !stdinIsTerminal() {
		return "", errors.New("standard input is not a terminal: pass --password-stdin to read the password from it")
	}
	in := bufio.NewReader(stdin)
	ask := func(prompt string) (string, error) {
		fmt.Fprint(stderr, prompt)
		// Turn echo off and refuse if the terminal is restricted (task review).
		if err := echoTerminal(false); err != nil {
			return "", fmt.Errorf("cannot turn the terminal's echo off (%v): pass --password-stdin to give the password on standard input", err)
		}
		// If the user interrupts, turn echo back on before exiting (task review).
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		done := make(chan struct{})
		go func() {
			select {
			case <-sig:
				_ = echoTerminal(true)
				fmt.Fprintln(stderr)
				os.Exit(130)
			case <-done:
			}
		}()
		defer close(done)
		defer signal.Stop(sig)
		// Restore echo before leaving, ignoring an error: the terminal was left
		// in -echo by stty before the password was read (if reading failed), and
		// restoring it is best-effort when one command already failed.
		defer func() { _ = echoTerminal(true); fmt.Fprintln(stderr) }()
		line, err := in.ReadString('\n')
		if err != nil {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	pw, err := ask("Password for " + name + ": ")
	if err != nil {
		return "", err
	}
	again, err := ask("Again: ")
	if err != nil {
		return "", err
	}
	if pw != again {
		return "", errors.New("the two passwords differ")
	}
	return pw, nil
}

// echoTerminal turns the terminal's echo off or on (see the file comment);
// the tests replace it.
var echoTerminal func(on bool) error = echo

func echo(on bool) error {
	arg := "-echo"
	if on {
		arg = "echo"
	}
	cmd := exec.Command("stty", arg)
	cmd.Stdin = os.Stdin
	return cmd.Run()
}

func runSA(args []string, stdout, stderr io.Writer) int {
	c := newCLI("sa", saUsage, stdout, stderr)
	description := c.fs.String("description", "", "what it is for")
	owner := c.fs.String("owner", "", "the user responsible for it")
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) == 0 {
		return c.usageError()
	}
	sub, rest := pos[0], pos[1:]
	one := func(path, verb string) int {
		if len(rest) != 1 {
			return c.usageError()
		}
		return c.done(c.post(path, authapi.NameRequest{Name: rest[0]}, nil), "service account %s %s", rest[0], verb)
	}
	switch sub {
	case "list":
		if len(rest) != 0 {
			return c.usageError()
		}
		var res authapi.ServiceAccountsResult
		if err := c.call(http.MethodGet, authapi.PathServiceAccounts, nil, nil, &res); err != nil {
			return c.finish(err)
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tSTATE\tOWNER\tGROUPS\tDESCRIPTION")
		for _, a := range res.ServiceAccounts {
			state := "enabled"
			if a.Disabled {
				state = "disabled"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", a.Name, state, orDash(a.Owner), list(a.Groups), a.Description)
		}
		tw.Flush()
		return 0
	case "create", "update":
		if len(rest) != 1 {
			return c.usageError()
		}
		path := authapi.PathSACreate
		if sub == "update" {
			path = authapi.PathSAUpdate
		}
		req := authapi.ServiceAccountRequest{Name: rest[0], Description: *description, Owner: *owner}
		return c.done(c.post(path, req, nil), "service account %s %sd", rest[0], sub)
	case "disable":
		return one(authapi.PathSADisable, "disabled")
	case "enable":
		return one(authapi.PathSAEnable, "enabled")
	case "delete":
		return one(authapi.PathSADelete, "deleted")
	case "groups":
		if len(rest) < 1 {
			return c.usageError()
		}
		return c.done(c.post(authapi.PathSAGroups, authapi.GroupsRequest{Name: rest[0], Groups: nonNil(rest[1:])}, nil),
			"service account %s is in: %s", rest[0], list(rest[1:]))
	}
	return c.usageError()
}

func runGroup(args []string, stdout, stderr io.Writer) int {
	c := newCLI("group", groupUsage, stdout, stderr)
	description := c.fs.String("description", "", "what the group is for")
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) == 0 {
		return c.usageError()
	}
	sub, rest := pos[0], pos[1:]
	switch sub {
	case "list":
		if len(rest) != 0 {
			return c.usageError()
		}
		var res authapi.GroupsResult
		if err := c.call(http.MethodGet, authapi.PathGroups, nil, nil, &res); err != nil {
			return c.finish(err)
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tADMIN\tGRANTS\tMEMBERS")
		for _, g := range res.Groups {
			var grants, members []string
			grants = append(grants, sortedGrants(g.Grants)...)
			for _, m := range g.Members {
				members = append(members, m.Name)
			}
			admin := "no"
			if g.Admin {
				admin = "yes"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", g.Name, admin, list(grants), list(members))
		}
		tw.Flush()
		return 0
	case "create":
		if len(rest) != 1 {
			return c.usageError()
		}
		return c.done(c.post(authapi.PathGroupCreate, authapi.GroupRequest{Name: rest[0], Description: *description}, nil),
			"group %s created", rest[0])
	case "grant":
		if len(rest) != 3 {
			return c.usageError()
		}
		return c.done(c.post(authapi.PathGroupGrant, authapi.GrantRequest{Group: rest[0], Repo: rest[1], Level: rest[2]}, nil),
			"group %s has %s on %s", rest[0], rest[2], rest[1])
	case "revoke":
		if len(rest) != 2 {
			return c.usageError()
		}
		return c.done(c.post(authapi.PathGroupRevoke, authapi.GrantRequest{Group: rest[0], Repo: rest[1]}, nil),
			"group %s no longer has a grant on %s", rest[0], rest[1])
	case "admin":
		if len(rest) != 2 || (rest[1] != "on" && rest[1] != "off") {
			return c.usageError()
		}
		return c.done(c.post(authapi.PathGroupAdmin, authapi.GroupAdminRequest{Group: rest[0], Admin: rest[1] == "on"}, nil),
			"group %s: admin %s", rest[0], rest[1])
	case "members":
		if len(rest) < 1 {
			return c.usageError()
		}
		return c.done(c.post(authapi.PathGroupMembers, authapi.MembersRequest{Group: rest[0], Members: nonNil(rest[1:])}, nil),
			"group %s has: %s", rest[0], list(rest[1:]))
	case "delete":
		if len(rest) != 1 {
			return c.usageError()
		}
		return c.done(c.post(authapi.PathGroupDelete, authapi.NameRequest{Name: rest[0]}, nil), "group %s deleted", rest[0])
	}
	return c.usageError()
}

// sortedGrants is "repo: level" for each grant, '*' first, then by repo.
func sortedGrants(g map[string]auth.Level) []string {
	var out []string
	if l, ok := g[auth.AllRepos]; ok {
		out = append(out, auth.AllRepos+": "+l.String())
	}
	repos := make([]string, 0, len(g))
	for r := range g {
		if r != auth.AllRepos {
			repos = append(repos, r)
		}
	}
	slices.Sort(repos)
	for _, r := range repos {
		out = append(out, r+": "+g[r].String())
	}
	return out
}

func runToken(args []string, stdout, stderr io.Writer) int {
	c := newCLI("token", tokenUsage, stdout, stderr)
	owner := c.fs.String("owner", "", "only this owner's tokens")
	state := c.fs.String("state", "", "only the tokens in this state")
	name := c.fs.String("name", "", "what the token is for")
	readOnly := c.fs.Bool("read-only", false, "cap the token at read")
	repos := c.fs.String("repos", "", "reach only these repos, comma-separated")
	expires := c.fs.String("expires", "", "how long it lives, in days")
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) == 0 {
		return c.usageError()
	}
	sub, rest := pos[0], pos[1:]
	switch sub {
	case "list":
		if len(rest) != 0 {
			return c.usageError()
		}
		q := url.Values{}
		if *owner != "" {
			q.Set("owner", *owner)
		}
		if *state != "" {
			q.Set("state", *state)
		}
		var res authapi.TokensResult
		if err := c.call(http.MethodGet, authapi.PathTokens, q, nil, &res); err != nil {
			return c.finish(err)
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tOWNER\tNAME\tSCOPE\tSTATE\tEXPIRES\tLAST USED")
		for _, t := range res.Tokens {
			scope := auth.ScopeText(t.ReadOnly, t.Repos)
			if len(t.Dormant) > 0 {
				scope += " (not configured: " + strings.Join(t.Dormant, ",") + ")"
			}
			used := "never"
			if !t.LastUsedAt.IsZero() {
				used = t.LastUsedAt.UTC().Format(time.RFC3339) + " from " + t.LastUsedIP
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Owner, orDash(t.Name), scope, t.State, day(t.ExpiresAt), used)
		}
		tw.Flush()
		return 0
	case "create":
		if len(rest) != 1 {
			return c.usageError()
		}
		days, err := parseDays(*expires)
		if err != nil {
			fmt.Fprintln(stderr, "kissmirror:", err)
			return 2
		}
		var res authapi.TokenCreated
		req := authapi.TokenRequest{Owner: rest[0], Name: *name, ReadOnly: *readOnly, Days: days, Repos: splitList(*repos)}
		if err := c.post(authapi.PathTokenCreate, req, &res); err != nil {
			return c.finish(err)
		}
		// The secret alone on standard output (§7.3), so that a script can
		// capture it; what a person reads goes to standard error.
		fmt.Fprintln(stdout, res.Secret)
		fmt.Fprintf(stderr, "token %s of %s, %s, expires %s; the secret above is shown once and stored nowhere\n",
			res.Token.ID, res.Token.Owner, auth.ScopeText(res.Token.ReadOnly, res.Token.Repos), day(res.Token.ExpiresAt))
		if len(res.Token.Dormant) > 0 {
			// Accepted, like a grant on a repo that is not configured (auth
			// spec §4.2): a typo is worth a word.
			fmt.Fprintf(stderr, "kissmirror: not configured, so the token reaches nothing there until they are: %s\n",
				strings.Join(res.Token.Dormant, ", "))
		}
		return 0
	case "revoke":
		if len(rest) != 1 {
			return c.usageError()
		}
		return c.done(c.post(authapi.PathTokenRevoke, authapi.TokenIDRequest{ID: rest[0]}, nil), "token %s revoked", rest[0])
	}
	return c.usageError()
}

// splitList reads a comma-separated flag: "a, b,c" is a, b and c; "" is
// none.
func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// parseDays reads --expires: a number of days, with or without its "d".
// "" is the configured default.
func parseDays(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
	if err != nil || n < 1 {
		return 0, fmt.Errorf("--expires %q is not a number of days (90d)", s)
	}
	return n, nil
}

func runAccess(args []string, stdout, stderr io.Writer) int {
	c := newCLI("access", accessUsage, stdout, stderr)
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) != 1 {
		return c.usageError()
	}
	var rep authz.AccessReport
	if err := c.call(http.MethodGet, authapi.PathAccess, url.Values{"target": {pos[0]}}, nil, &rep); err != nil {
		return c.finish(err)
	}
	who := fmt.Sprintf("%s %s", strings.ReplaceAll(string(rep.Principal.Kind), "_", " "), rep.Principal.Name)
	if rep.Principal.TokenID != "" {
		who = fmt.Sprintf("token %s of %s", rep.Principal.TokenID, who)
		who += ", " + auth.ScopeText(rep.Principal.ReadOnly, rep.Principal.Repos)
		who += ", " + rep.TokenState
	}
	if rep.Disabled {
		who += ", disabled"
	}
	fmt.Fprintln(stdout, who)
	fmt.Fprintln(stdout, "groups:", list(rep.Groups))
	admin := "no"
	if rep.Admin {
		admin = "yes, from " + rep.AdminGroup
	}
	fmt.Fprintln(stdout, "admin:", admin)
	fmt.Fprintln(stdout)
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tLEVEL\tFROM")
	for _, r := range rep.Repos {
		name := r.Repo
		if r.Hosted {
			name += " (hosted)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", name, levelString(r.Level), orDash(r.Group))
	}
	for _, g := range rep.Dormant {
		fmt.Fprintf(tw, "%s (unknown repo)\t%s\t%s\n", g.Repo, levelString(g.Level), g.Group)
	}
	for _, r := range rep.DormantScope {
		fmt.Fprintf(tw, "%s (unknown repo, in the token's repos)\tnone\t-\n", r)
	}
	tw.Flush()
	return 0
}

func levelString(l auth.Level) string {
	if l == auth.None {
		return "none"
	}
	return l.String()
}

func runAudit(args []string, stdout, stderr io.Writer) int {
	c := newCLI("audit", auditUsage, stdout, stderr)
	actor := c.fs.String("actor", "", "only this actor")
	action := c.fs.String("action", "", "only this action, or a prefix ending in '.'")
	result := c.fs.String("result", "", "only this result")
	since := c.fs.String("since", "", "from this time")
	until := c.fs.String("until", "", "before this time")
	limit := c.fs.Int("limit", 0, "at most this many records")
	cursor := c.fs.String("cursor", "", "the page after this cursor")
	asJSON := c.fs.Bool("json", false, "one JSON record per line")
	data := c.fs.String("data", "", "the data directory (verify)")
	allowEmpty := c.fs.Bool("allow-empty", false, "a log with no record is expected (verify)")
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) == 1 && pos[0] == "verify" {
		return auditVerify(c, *since, *data, *allowEmpty)
	}
	if len(pos) != 0 || *data != "" || *allowEmpty {
		return c.usageError()
	}
	q := url.Values{}
	for k, v := range map[string]string{"actor": *actor, "action": *action, "result": *result, "since": *since, "until": *until, "cursor": *cursor} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if *limit != 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	var res authapi.AuditResult
	if err := c.call(http.MethodGet, authapi.PathAudit, q, nil, &res); err != nil {
		return c.finish(err)
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		for _, r := range res.Records {
			if err := enc.Encode(r); err != nil {
				return c.finish(err)
			}
		}
	} else {
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "TIME\tSEQ\tACTOR\tVIA\tACTION\tTARGET\tRESULT\tDETAIL")
		for _, r := range res.Records {
			detail := ""
			if len(r.Detail) > 0 {
				b, _ := json.Marshal(r.Detail)
				detail = string(b)
			}
			if r.Count > 0 {
				detail = strings.TrimSpace(fmt.Sprintf("×%d %s", r.Count, detail))
			}
			fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\n", r.TS.UTC().Format(time.RFC3339), r.Seq, r.Actor, r.Via,
				r.Action, orDash(r.Target), r.Result, detail)
		}
		tw.Flush()
	}
	if res.Next != "" {
		fmt.Fprintf(stderr, "more records: --cursor %s\n", res.Next)
	}
	return 0
}

// auditVerify is `audit verify`: from the data directory when --data is
// given, through the socket otherwise. Exit 1 names the first line whose seq
// or prev does not follow, or says that the log holds no record at all:
// every start of an instance with auth writes records, so a log with none is
// more likely wiped than new, and "ok" would tell a check run by cron that
// all is well (auth spec §19). A --since window with no record is a quiet
// instance, and passes.
func auditVerify(c *cli, since, data string, allowEmpty bool) int {
	var v audit.Verification
	if data != "" {
		t, err := authapi.ParseTime(since, time.Now())
		if err != nil {
			fmt.Fprintln(c.stderr, "kissmirror: --since:", err)
			return 2
		}
		if v, err = audit.Verify(filepath.Join(data, "audit"), t); err != nil {
			return c.finish(err)
		}
	} else {
		q := url.Values{}
		if since != "" {
			q.Set("since", since)
		}
		if err := c.call(http.MethodGet, authapi.PathVerify, q, nil, &v); err != nil {
			return c.finish(err)
		}
	}
	if v.Problem != nil {
		fmt.Fprintf(c.stdout, "%s:%d: %s\n", v.Problem.File, v.Problem.Line, v.Problem.Reason)
		if v.Problem.Start {
			// Every record read chains; what is wrong is what was never
			// read (fix wave I2).
			fmt.Fprintln(c.stderr, "kissmirror: the log does not start at its first record")
		} else {
			fmt.Fprintf(c.stderr, "kissmirror: the audit chain breaks after %d good records\n", v.Checked)
		}
		return 1
	}
	if v.Checked == 0 && v.LogLast == 0 && !allowEmpty {
		fmt.Fprintln(c.stderr, "kissmirror: the audit log holds no record at all: a log that was wiped looks like this; compare with the copy the SIEM holds, or pass --allow-empty if it is meant to be empty")
		return 1
	}
	if v.Checked == 0 && v.LogLast > 0 {
		fmt.Fprintf(c.stdout, "ok: no record since %s; the log ends at seq %d\n", since, v.LogLast)
		return 0
	}
	anchor := "the start of the log"
	if v.AnchorPruned {
		anchor = "the hash an audit.prune record names"
	} else if v.Checked > 0 && v.Anchor != emptySHA256 {
		anchor = "a record before --since, not checked"
	}
	fmt.Fprintf(c.stdout, "ok: %d records chained, anchored at %s\n", v.Checked, anchor)
	return 0
}

// emptySHA256 is the prev of the first record ever written (§8.1).
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func runAuth(args []string, stdout, stderr io.Writer) int {
	c := newCLI("auth", authUsage, stdout, stderr)
	data := c.fs.String("data", "", "the data directory (check)")
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) == 0 {
		return c.usageError()
	}
	switch {
	case pos[0] == "export" && len(pos) == 1 && *data == "":
		var doc json.RawMessage
		if err := c.call(http.MethodGet, authapi.PathExport, nil, nil, &doc); err != nil {
			return c.finish(err)
		}
		stdout.Write(doc)
		fmt.Fprintln(stdout)
		fmt.Fprintln(stderr, "the export holds password and token hashes: keep it where the data directory's backups are kept")
		return 0
	case pos[0] == "import" && len(pos) == 2 && *data == "":
		b, err := os.ReadFile(pos[1])
		if err != nil {
			return c.finish(err)
		}
		var res authapi.ImportResult
		if err := c.post(authapi.PathImport, json.RawMessage(b), &res); err != nil {
			return c.finish(err)
		}
		fmt.Fprintf(stdout, "imported %d users, %d service accounts, %d groups, %d tokens\n",
			res.Users, res.ServiceAccounts, res.Groups, res.Tokens)
		return 0
	case pos[0] == "check" && len(pos) == 1:
		var problems []string
		if *data != "" {
			for _, err := range auth.Check(filepath.Join(*data, "auth")) {
				problems = append(problems, err.Error())
			}
		} else {
			var res authapi.CheckResult
			if err := c.call(http.MethodGet, authapi.PathCheck, nil, nil, &res); err != nil {
				return c.finish(err)
			}
			problems = res.Problems
		}
		for _, p := range problems {
			fmt.Fprintln(stdout, p)
		}
		if len(problems) > 0 {
			fmt.Fprintf(stderr, "kissmirror: %d identity records cannot be read; the instance does not start until they can\n", len(problems))
			return 1
		}
		fmt.Fprintln(stdout, "ok: every identity record reads")
		return 0
	}
	return c.usageError()
}

// list is a comma-separated list, "-" when empty.
func list(s []string) string {
	if len(s) == 0 {
		return "-"
	}
	return strings.Join(s, ", ")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func day(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.DateOnly)
}

// nonNil keeps an empty list a list: "no group" is [] in the request, which
// the API reads as "none" rather than as a missing field.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
