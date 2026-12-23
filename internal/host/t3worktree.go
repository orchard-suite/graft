package host

import (
	"encoding/json"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

// A session that builds in a repository starts as a thread of the T3 Code
// project that holds it, in a worktree T3 Code makes for that thread
// alone, cut from the default branch as the forge holds it. So two
// builders the hub starts at once never share a folder, and each lands
// from its own. T3 Code keeps the worktree with the thread: a resume goes
// on in it, and T3 Code clears it away as it does its own.

// t3Project is what T3 Code's list says of one project.
type t3Project struct {
	ID       string `json:"id"`
	Root     string `json:"workspaceRoot"`
	Identity *struct {
		Key    string `json:"canonicalKey"`
		Origin *struct {
			Key string `json:"canonicalKey"`
		} `json:"origin"`
	} `json:"repositoryIdentity"`
	Archived *string `json:"archivedAt"`
	Deleted  *string `json:"deletedAt"`
}

// names says whether the project is a copy of the repository, named
// host/owner/name: by what T3 Code says it is, else by its origin remote.
func (p t3Project) names(repository string, remote func(root string) string) bool {
	if p.Archived != nil || p.Deleted != nil || p.Root == "" {
		return false
	}
	if p.Identity != nil {
		if p.Identity.Origin != nil && strings.EqualFold(p.Identity.Origin.Key, repository) {
			return true
		}
		return strings.EqualFold(p.Identity.Key, repository)
	}
	return strings.EqualFold(repositoryOf(remote(p.Root)), repository)
}

// repositoryOf is a git remote's address as the hub names a repository,
// host/owner/name: git@github.com:acme/shop.git and
// https://github.com/acme/shop are both github.com/acme/shop. An address
// that names no host is "".
func repositoryOf(remote string) string {
	remote = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(remote), "/"), ".git")
	if remote == "" {
		return ""
	}
	host, path := "", ""
	if u, err := url.Parse(remote); err == nil && u.Host != "" {
		host, path = u.Hostname(), u.Path
	} else if at, rest, ok := strings.Cut(remote, ":"); ok && !strings.Contains(at, "/") {
		// The short form: user@host:owner/name.
		host, path = at[strings.LastIndex(at, "@")+1:], rest
	}
	path = strings.Trim(path, "/")
	if host == "" || path == "" {
		return ""
	}
	return strings.ToLower(host) + "/" + path
}

func git(root string, args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", root}, args...)...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// baseOf is the branch a new worktree of the copy at root is cut from,
// as origin names its default branch; "" when origin names none.
func baseOf(root string) string {
	if head := git(root, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); head != "" {
		return head
	}
	for _, branch := range []string{"origin/main", "origin/master"} {
		if git(root, "rev-parse", "--verify", "--quiet", "refs/remotes/"+branch) != "" {
			return branch
		}
	}
	return ""
}

// builds answers the project a session that builds in the repository
// starts in, and the branch its worktree is cut from; "" when the hub
// named no repository, T3 Code holds no project of it, or its origin
// names no default branch. The caller holds mu.
func (a *T3Code) builds(l *t3Line, repository string) (project, base string) {
	if repository == "" {
		return "", ""
	}
	for _, p := range t3Projects(l) {
		if !p.names(repository, func(root string) string { return git(root, "remote", "get-url", "origin") }) {
			continue
		}
		if base := baseOf(p.Root); base != "" {
			return p.ID, base
		}
	}
	return "", ""
}

// t3Projects reads T3 Code's projects once, from its list as it stands.
func t3Projects(l *t3Line) []t3Project {
	got := make(chan []t3Project, 1)
	id, err := l.subscribe("orchestration.subscribeShell", map[string]any{}, func(item json.RawMessage, ended error) {
		var first struct {
			Kind     string `json:"kind"`
			Snapshot *struct {
				Projects []t3Project `json:"projects"`
			} `json:"snapshot"`
		}
		if ended != nil || json.Unmarshal(item, &first) != nil || first.Snapshot == nil {
			return
		}
		select {
		case got <- first.Snapshot.Projects:
		default:
		}
	})
	if err != nil {
		return nil
	}
	defer l.drop(id)
	select {
	case projects := <-got:
		return projects
	case <-l.gone:
		return nil
	case <-time.After(20 * time.Second):
		return nil
	}
}
