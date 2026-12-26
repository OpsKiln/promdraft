package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"strings"

	"github.com/aymanbagabas/go-udiff"

	"github.com/OpsKiln/promdraft/internal/promcfg"
	"github.com/OpsKiln/promdraft/internal/publish"
	"github.com/OpsKiln/promdraft/internal/store"
)

// state is the live configuration next to the draft.
type state struct {
	version    int64
	draft      map[string]store.DraftFile
	live, next *promcfg.Snapshot
	secrets    promcfg.Secrets
}

func overlay(draft map[string]store.DraftFile) promcfg.Overlay {
	o := promcfg.Overlay{}
	for p, f := range draft {
		o[p] = f.Content
	}
	return o
}

func (s *Server) load() (*state, error) {
	st := &state{secrets: promcfg.Secrets{}}
	var err error
	if st.version, st.draft, err = s.store.Draft(); err != nil {
		return nil, err
	}
	if st.live, err = s.dir.Load(nil); err != nil {
		// The message can name a file, but it never holds file content.
		return nil, fail(http.StatusUnprocessableEntity, "the live configuration cannot be read: "+err.Error())
	}
	st.next = st.live
	if len(st.draft) > 0 {
		if st.next, err = s.dir.Load(overlay(st.draft)); err != nil {
			return nil, fail(http.StatusUnprocessableEntity, "the draft cannot be read, discard it or fix it in the YAML editor: "+err.Error())
		}
	}
	for _, snap := range []*promcfg.Snapshot{st.live, st.next} {
		for _, f := range snap.Files {
			if _, known, err := s.redact.Redact(f.Content); err == nil {
				for k, v := range known {
					st.secrets[k] = v
				}
			}
		}
	}
	return st, nil
}

func (s *Server) check(snap *promcfg.Snapshot, secrets promcfg.Secrets) []promcfg.Issue {
	issues := s.valid.Validate(snap)
	for i := range issues {
		issues[i].Message = secrets.Hide(issues[i].Message)
	}
	return issues
}

func liveHash(snap *promcfg.Snapshot, name string) string {
	if f, ok := snap.Files[name]; ok {
		return store.Hash(f.Content)
	}
	return ""
}

// diskHash also sees files that the live configuration does not name yet.
func (s *Server) diskHash(name string) (string, error) {
	b, err := s.dir.ReadDisk(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return store.Hash(b), nil
}

// save puts one file in the draft. A form edit must not add new errors.
func (s *Server) save(r *request, st *state, version int64, name string, content []byte, form bool) (any, error) {
	if version != st.version {
		return nil, store.ErrStale
	}
	if len(content) > promcfg.MaxFileSize {
		return nil, bad("the file is larger than 2 MB")
	}
	if _, ok := st.next.Accepts(name); !ok {
		return nil, bad("prometheus.yml does not name this file. Add its path to rule_files, scrape_config_files or file_sd_configs first")
	}
	if content != nil {
		if _, _, err := s.redact.Redact(content); err != nil {
			return nil, fail(http.StatusUnprocessableEntity, st.secrets.Hide(err.Error()))
		}
	} else if name == s.dir.Main {
		return nil, bad("the main file cannot be deleted")
	}
	disk, err := s.diskHash(name)
	if err != nil {
		return nil, err
	}
	base := disk
	if old, ok := st.draft[name]; ok {
		base = old.Base // Keep the start point, so that a conflict stays visible.
	}
	over := overlay(st.draft)
	over[name] = content
	next, err := s.dir.Load(over)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, st.secrets.Hide(err.Error()))
	}
	issues := s.check(next, st.secrets)
	if form {
		old := map[string]int{}
		for _, i := range s.check(st.next, st.secrets) {
			old[i.File+i.Message]++
		}
		var fresh []promcfg.Issue
		for _, i := range issues {
			if old[i.File+i.Message]--; old[i.File+i.Message] < 0 && i.Severity == "error" {
				fresh = append(fresh, i)
			}
		}
		if len(fresh) > 0 {
			return nil, &apiError{status: http.StatusUnprocessableEntity, msg: fresh[0].Message, issues: fresh}
		}
	}
	unchanged := base == disk && ((content == nil && disk == "") || (content != nil && store.Hash(content) == disk))
	if unchanged {
		err = s.store.SaveDraft(version, nil, []string{name})
	} else {
		err = s.store.SaveDraft(version, []store.DraftFile{{Path: name, Content: content, Base: base, Author: r.user.Username}}, nil)
	}
	if err != nil {
		return nil, err
	}
	action := "draft saved"
	if content == nil {
		action = "draft file deleted"
	}
	s.audited(r, r.user.Username, action, name)
	return map[string]any{"version": version + 1, "issues": issues}, nil
}

type fileInfo struct {
	Path   string       `json:"path"`
	Kind   promcfg.Kind `json:"kind"`
	Status string       `json:"status"`
	Author string       `json:"author,omitempty"`
	Size   int          `json:"size"`
}

func fileList(st *state) []fileInfo {
	out := []fileInfo{}
	for _, p := range st.next.Paths() {
		f := st.next.Files[p]
		i := fileInfo{Path: p, Kind: f.Kind, Status: "unchanged", Size: len(f.Content)}
		if d, ok := st.draft[p]; ok {
			i.Status, i.Author = "changed", d.Author
			if d.Base == "" {
				i.Status = "added"
			}
		}
		out = append(out, i)
	}
	for _, p := range st.live.Paths() {
		if d, ok := st.draft[p]; ok && d.Content == nil {
			out = append(out, fileInfo{Path: p, Kind: st.live.Files[p].Kind, Status: "deleted", Author: d.Author})
		}
	}
	return out
}

func (s *Server) listFiles(*request) (any, error) {
	st, err := s.load()
	if err != nil {
		return nil, err
	}
	return map[string]any{"version": st.version, "files": fileList(st),
		"rulePatterns": st.next.Patterns(promcfg.KindRules), "targetPatterns": st.next.Patterns(promcfg.KindTargets)}, nil
}

func (s *Server) getFile(r *request) (any, error) {
	st, err := s.load()
	if err != nil {
		return nil, err
	}
	name := r.URL.Query().Get("path")
	f, ok := st.next.Files[name]
	if !ok {
		return nil, store.ErrNotFound
	}
	text, known, err := s.redact.Redact(f.Content)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err.Error())
	}
	return map[string]any{"version": st.version, "path": name, "kind": f.Kind, "content": text, "hidden": len(known)}, nil
}

func (s *Server) putFile(r *request) (any, error) {
	var in struct {
		Version       int64
		Path, Content string
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return nil, err
	}
	content, err := s.redact.Restore(in.Content, st.secrets)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err.Error())
	}
	if content == nil {
		content = []byte{}
	}
	return s.save(r, st, in.Version, in.Path, content, false)
}

type pathInput struct {
	Version int64
	Path    string
}

func (s *Server) deleteFile(r *request) (any, error) {
	var in pathInput
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return nil, err
	}
	if _, ok := st.next.Files[in.Path]; !ok {
		return nil, store.ErrNotFound
	}
	return s.save(r, st, in.Version, in.Path, nil, false)
}

// discard drops one file, or the whole draft when the path is empty.
func (s *Server) discard(r *request) (any, error) {
	var in pathInput
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, draft, err := s.store.Draft()
	if err != nil {
		return nil, err
	}
	var drop []string
	for p := range draft {
		if in.Path == "" || p == in.Path {
			drop = append(drop, p)
		}
	}
	if len(drop) == 0 {
		return nil, store.ErrNotFound
	}
	if err := s.store.SaveDraft(in.Version, nil, drop); err != nil {
		return nil, err
	}
	s.audited(r, r.user.Username, "draft discarded", strings.Join(drop, ", "))
	return map[string]any{"version": in.Version + 1}, nil
}

// rebase keeps the draft of a file although the file on disk changed.
func (s *Server) rebase(r *request) (any, error) {
	var in pathInput
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, draft, err := s.store.Draft()
	if err != nil {
		return nil, err
	}
	f, ok := draft[in.Path]
	if !ok {
		return nil, store.ErrNotFound
	}
	if f.Base, err = s.diskHash(in.Path); err != nil {
		return nil, err
	}
	if err := s.store.SaveDraft(in.Version, []store.DraftFile{f}, nil); err != nil {
		return nil, err
	}
	s.audited(r, r.user.Username, "draft kept over a change on disk", in.Path)
	return map[string]any{"version": in.Version + 1}, nil
}

type fileDiff struct {
	Path     string `json:"path"`
	Status   string `json:"status"`
	Author   string `json:"author,omitempty"`
	Conflict bool   `json:"conflict"`
	Diff     string `json:"diff"`
}

// diff compares two versions after their secrets are hidden.
func (s *Server) diff(name string, before, after []byte) fileDiff {
	d := fileDiff{Path: name, Status: "changed"}
	if before == nil {
		d.Status = "added"
	}
	if after == nil {
		d.Status = "deleted"
	}
	a, _, err1 := s.redact.Redact(before)
	b, _, err2 := s.redact.Redact(after)
	if err1 != nil || err2 != nil {
		d.Diff = "(the change is hidden, because this file holds a secret in a layout that cannot be hidden)"
		return d
	}
	d.Diff = udiff.Unified("live/"+name, "draft/"+name, a, b)
	return d
}

func (s *Server) diffs(st *state) ([]fileDiff, error) {
	out := []fileDiff{}
	for _, i := range fileList(st) {
		f, ok := st.draft[i.Path]
		if !ok {
			continue
		}
		disk, err := s.dir.ReadDisk(i.Path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		hash := ""
		if err == nil {
			hash = store.Hash(disk)
		} else {
			disk = nil
		}
		d := s.diff(i.Path, disk, f.Content)
		d.Author, d.Conflict = f.Author, hash != f.Base
		out = append(out, d)
	}
	return out, nil
}

func removals(changes []promcfg.Change) int {
	n := 0
	for _, c := range changes {
		if c.Action == "removed" {
			n++
		}
	}
	return n
}

func (s *Server) review(*request) (any, error) {
	st, err := s.load()
	if err != nil {
		return nil, err
	}
	diffs, err := s.diffs(st)
	if err != nil {
		return nil, err
	}
	changes := promcfg.Compare(st.live, st.next)
	return map[string]any{"version": st.version, "files": diffs, "changes": changes,
		"removals": removals(changes), "issues": s.check(st.next, st.secrets)}, nil
}

func contents(snap *promcfg.Snapshot) map[string][]byte {
	out := map[string][]byte{}
	for p, f := range snap.Files {
		out[p] = f.Content
	}
	return out
}

func sameFiles(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for p, x := range a {
		if y, ok := b[p]; !ok || string(x) != string(y) {
			return false
		}
	}
	return true
}

// publish writes the draft that the admin reviewed, reloads Prometheus, and
// puts the old files back when Prometheus refuses the new ones.
func (s *Server) publish(r *request) (any, error) {
	var in struct {
		Version         int64
		Message         string
		ConfirmRemovals int
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	in.Message = strings.TrimSpace(in.Message)
	if in.Message == "" || len(in.Message) > 500 {
		return nil, bad("write a message of at most 500 characters")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return nil, err
	}
	if st.version != in.Version {
		return nil, store.ErrStale
	}
	if len(st.draft) == 0 {
		return nil, bad("there is nothing to publish")
	}
	if issues := s.check(st.next, st.secrets); promcfg.HasErrors(issues) {
		return nil, &apiError{status: http.StatusUnprocessableEntity, msg: "fix the errors first", issues: issues}
	}
	if n := removals(promcfg.Compare(st.live, st.next)); n != in.ConfirmRemovals {
		return nil, fail(http.StatusConflict, fmt.Sprintf("this removes %d jobs or rules; confirm that number", n))
	}
	changes, before := map[string][]byte{}, map[string][]byte{}
	for name, f := range st.draft {
		if _, ok := st.next.Accepts(name); !ok {
			if _, ok := st.live.Accepts(name); !ok || f.Content != nil {
				return nil, bad(name + " is not named by prometheus.yml any more; discard it first")
			}
		}
		old, err := s.dir.ReadDisk(name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		hash := ""
		if err == nil {
			hash = store.Hash(old)
			if old == nil {
				old = []byte{}
			}
		} else {
			old = nil
		}
		if hash != f.Base {
			return nil, fail(http.StatusConflict, name+" changed on disk since the draft started; review it again")
		}
		changes[name], before[name] = f.Content, old
	}
	if err := s.keepBaseline(st); err != nil {
		return nil, err
	}
	id, err := s.store.AddRevision(r.user.Username, in.Message, store.StatusPending, contents(st.next))
	if err != nil {
		return nil, err
	}
	// From here on, a closed browser must not stop the work halfway.
	ctx := context.WithoutCancel(r.Context())
	err = publish.Write(s.dir.Root, changes)
	if err == nil {
		err = s.prom.Reload(ctx)
	}
	if err != nil {
		note := st.secrets.Hide(err.Error())
		if werr := publish.Write(s.dir.Root, before); werr != nil {
			s.log.Error("could not put the old files back", "error", werr)
			note += " The old files could NOT be put back: " + werr.Error()
		} else if rerr := s.prom.Reload(ctx); rerr != nil {
			note += " The old files are back, but the second reload failed too."
		} else {
			note += " The old files are back and Prometheus runs with them."
		}
		if ferr := s.store.FinishRevision(id, store.StatusFailed, note, 0); ferr != nil {
			s.log.Error("finish revision", "error", ferr)
		}
		s.audited(r, r.user.Username, "publish failed", fmt.Sprintf("revision %d: %s", id, note))
		return nil, fail(http.StatusBadGateway, note)
	}
	if err := s.store.FinishRevision(id, store.StatusPublished, "", st.version); err != nil {
		return nil, err
	}
	s.audited(r, r.user.Username, "published", fmt.Sprintf("revision %d: %s", id, in.Message))
	return map[string]any{"revision": id}, nil
}

// keepBaseline saves the state on disk when no revision holds it, so that a
// rollback can always return to it.
func (s *Server) keepBaseline(st *state) error {
	revs, err := s.store.Revisions(200)
	if err != nil {
		return err
	}
	files := contents(st.live)
	for _, rev := range revs {
		if rev.Status == store.StatusFailed {
			continue
		}
		old, err := s.store.RevisionFiles(rev.ID)
		if err != nil {
			return err
		}
		if sameFiles(old, files) {
			return nil
		}
		break
	}
	_, err = s.store.AddRevision("", "Files found on disk", store.StatusBaseline, files)
	return err
}

func (s *Server) revisions(*request) (any, error) {
	revs, err := s.store.Revisions(200)
	return map[string]any{"revisions": revs}, err
}

// revisionDiff compares a revision with the live files.
func (s *Server) revisionDiff(r *request) (any, error) {
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil {
		return nil, bad("which revision?")
	}
	old, err := s.store.RevisionFiles(id)
	if err != nil {
		return nil, err
	}
	live, err := s.dir.Load(nil)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err.Error())
	}
	now := contents(live)
	out := []fileDiff{}
	for _, p := range live.Paths() {
		if b, ok := old[p]; !ok {
			out = append(out, s.diff(p, now[p], nil))
		} else if string(b) != string(now[p]) {
			out = append(out, s.diff(p, now[p], b))
		}
	}
	for p, b := range old {
		if _, ok := now[p]; !ok {
			out = append(out, s.diff(p, nil, b))
		}
	}
	return map[string]any{"files": out}, nil
}

// restore copies an old revision into the draft. It goes live only after the
// same review and publish steps as any other change.
func (s *Server) restore(r *request) (any, error) {
	var in struct{ ID, Version int64 }
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	version, draft, err := s.store.Draft()
	if err != nil {
		return nil, err
	}
	if version != in.Version {
		return nil, store.ErrStale
	}
	if len(draft) > 0 {
		return nil, fail(http.StatusConflict, "publish or discard the current draft first")
	}
	old, err := s.store.RevisionFiles(in.ID)
	if err != nil {
		return nil, err
	}
	live, err := s.dir.Load(nil)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err.Error())
	}
	target, err := s.dir.Load(promcfg.Overlay(old))
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err.Error())
	}
	var put []store.DraftFile
	for p, b := range old {
		if _, ok := target.Accepts(p); !ok {
			continue
		}
		hash, err := s.diskHash(p)
		if err != nil {
			return nil, err
		}
		if hash != store.Hash(b) {
			put = append(put, store.DraftFile{Path: p, Content: b, Base: hash, Author: r.user.Username})
		}
	}
	for p := range target.Files { // Files that the revision did not have.
		if _, ok := old[p]; !ok {
			put = append(put, store.DraftFile{Path: p, Base: liveOr(live, p, s), Author: r.user.Username})
		}
	}
	if len(put) == 0 {
		return nil, bad("the live files already match this revision")
	}
	if err := s.store.SaveDraft(version, put, nil); err != nil {
		return nil, err
	}
	s.audited(r, r.user.Username, "revision restored to draft", fmt.Sprintf("revision %d", in.ID))
	return map[string]any{"version": version + 1}, nil
}

func liveOr(live *promcfg.Snapshot, p string, s *Server) string {
	if h := liveHash(live, p); h != "" {
		return h
	}
	h, _ := s.diskHash(p)
	return h
}

func (s *Server) overview(r *request) (any, error) {
	status := s.prom.Status(r.Context())
	revs, err := s.store.Revisions(5)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"prometheus": status, "library": s.library, "revisions": revs, "experimental": s.valid.ExperimentalPromQL}
	_, writable := s.dir.Check()
	config := map[string]any{"path": s.dir.File(), "loaded": status.ConfigFile, "writable": writable == nil,
		"mismatch": status.ConfigFile != "" && !s.dir.Same(status.ConfigFile)}
	out["config"] = config
	st, err := s.load()
	if err != nil {
		var e *apiError
		if errors.As(err, &e) {
			out["problem"] = e.msg
			return out, nil
		}
		return nil, err
	}
	alerts, records := 0, 0
	for _, f := range st.next.Files {
		if f.Kind != promcfg.KindRules {
			continue
		}
		_, root, err := s.hidden(f.Content)
		if err != nil {
			continue
		}
		for _, g := range s.readGroups(root) {
			for _, rule := range g.Rules {
				if rule.Type == "alert" {
					alerts++
				} else {
					records++
				}
			}
		}
	}
	jobs := 0
	for _, f := range st.next.Files {
		if f.Kind == promcfg.KindMain || f.Kind == promcfg.KindScrape {
			if _, root, err := s.hidden(f.Content); err == nil {
				jobs += len(readJobs(f.Path, root))
			}
		}
	}
	out["counts"] = map[string]int{"jobs": jobs, "alerts": alerts, "records": records, "files": len(st.next.Files), "draft": len(st.draft)}
	config["unmanaged"] = st.live.Unmanaged
	out["issues"] = s.check(st.next, st.secrets)
	out["version"] = st.version
	return out, nil
}
