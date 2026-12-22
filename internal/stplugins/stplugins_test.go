package stplugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func write(t *testing.T, file, data string) {
	t.Helper()
	check(t, os.MkdirAll(filepath.Dir(file), 0755))
	check(t, os.WriteFile(file, []byte(data), 0644))
}
func fixture(t *testing.T, valid bool) (*ExtensionManager, string, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git unavailable")
	}
	root := t.TempDir()
	repo := filepath.Join(root, "work")
	bare := filepath.Join(root, "demo.git")
	check(t, os.Mkdir(repo, 0755))
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) { t.Helper(); _, err := git(t.Context(), repo, args...); check(t, err) }
	run("init", "-b", "main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.org")
	write(t, filepath.Join(repo, "index.js"), "initial")
	if valid {
		write(t, filepath.Join(repo, "manifest.json"), `{"version":"1","display_name":"Demo","author":"Test"}`)
	}
	run("add", ".")
	run("commit", "-m", "initial")
	run("branch", "feature/test")
	run("clone", "--bare", ".", bare)
	run("remote", "add", "origin", bare)
	m := NewExtensionManager(filepath.Join(root, "local"), filepath.Join(root, "global"))
	return m, repo, (&url.URL{Scheme: "file", Path: bare}).String()
}
func TestExtensionLifecycle(t *testing.T) {
	m, repo, remote := fixture(t, true)
	ctx := t.Context()
	if _, err := m.Install(ctx, remote, "", false); !errors.Is(err, ErrInvalidURL) {
		t.Fatal(err)
	}
	m.AllowFileURLs = true
	install, err := m.Install(ctx, remote, "main", false)
	check(t, err)
	if install.FolderName != "demo" || install.DisplayName != "Demo" || install.Version != "1" || install.Author != "Test" {
		t.Fatal(install)
	}
	if _, err = m.Install(ctx, remote, "", false); !errors.Is(err, ErrAlreadyExists) {
		t.Fatal(err)
	}
	list, err := m.Discover()
	check(t, err)
	if len(list) != 1 || list[0].Name != "third-party/demo" || list[0].Type != "local" {
		t.Fatal(list)
	}
	b, err := json.Marshal(list[0])
	check(t, err)
	var fields map[string]any
	check(t, json.Unmarshal(b, &fields))
	if len(fields) != 3 || fields["manifest"] == nil {
		t.Fatal(fields)
	}
	v, err := m.Version(ctx, "third-party/demo", false)
	check(t, err)
	if !v.IsUpToDate || v.CurrentBranchName != "main" || v.RemoteUrl != remote {
		t.Fatal(v)
	}
	details, err := m.ListDetailed()
	check(t, err)
	if len(details) != 1 || !details[0].IsGit || details[0].Commit != v.CurrentCommitHash {
		t.Fatal(details)
	}
	write(t, filepath.Join(repo, "index.js"), "changed")
	_, err = git(ctx, repo, "commit", "-am", "changed")
	check(t, err)
	_, err = git(ctx, repo, "push", "origin", "main")
	check(t, err)
	want, err := git(ctx, repo, "rev-parse", "HEAD")
	check(t, err)
	v, err = m.Version(ctx, "demo", false)
	check(t, err)
	if v.IsUpToDate {
		t.Fatal(v)
	}
	update, err := m.Update(ctx, "third-party/demo", false)
	check(t, err)
	if update.ShortCommitHash != want[:7] || update.IsUpToDate {
		t.Fatal(update)
	}
	asset, err := m.ResolveAssetPath("demo", "index.js")
	check(t, err)
	data, err := os.ReadFile(asset)
	check(t, err)
	if string(data) != "changed" {
		t.Fatal(string(data))
	}
	branches, err := m.Branches(ctx, "demo", false)
	check(t, err)
	found := false
	for _, b := range branches {
		if b.Name == "origin/feature/test" {
			found = true
		}
		if b.Name == "origin/HEAD" {
			t.Fatal(b)
		}
	}
	if !found {
		t.Fatal(branches)
	}
	for _, branch := range []string{"origin/feature/test", "main", "origin/feature/test", "origin/main"} {
		check(t, m.SwitchBranch(ctx, "demo", branch, false))
		current, err := localVersion(ctx, install.ExtensionPath)
		check(t, err)
		if current.CurrentBranchName != strings.TrimPrefix(branch, "origin/") {
			t.Fatal(current)
		}
	}
	check(t, m.Move("third-party/demo", "local", "global"))
	check(t, m.Move("demo", "global", "local"))
	_, err = m.Delete("demo", false)
	check(t, err)
	if _, err = m.Delete("demo", false); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
func TestRollback(t *testing.T) {
	m, _, remote := fixture(t, false)
	m.AllowFileURLs = true
	if _, err := m.Install(t.Context(), remote, "", true); !errors.Is(err, ErrInvalidManifest) {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(m.global)
	check(t, err)
	if len(entries) != 0 {
		t.Fatal(entries)
	}
}
func TestAssets(t *testing.T) {
	root := t.TempDir()
	m := NewExtensionManager(filepath.Join(root, "local"), filepath.Join(root, "global"))
	for _, dir := range []string{m.local, m.global} {
		write(t, filepath.Join(dir, "demo", "manifest.json"), "{}")
		write(t, filepath.Join(dir, "demo", "index.js"), dir)
	}
	write(t, filepath.Join(m.local, "bad", "manifest.json"), "null")
	list, err := m.Discover()
	check(t, err)
	if len(list) != 1 || list[0].Type != "local" {
		t.Fatal(list)
	}
	v, err := m.Version(t.Context(), "demo", false)
	check(t, err)
	if *v != (VersionInfo{IsUpToDate: true}) {
		t.Fatal(v)
	}
	if err = m.Move("demo", "local", "global"); !errors.Is(err, ErrAlreadyExists) {
		t.Fatal(err)
	}
	check(t, os.Symlink(root, filepath.Join(m.local, "demo", "escape")))
	for _, rel := range []string{"../index.js", "/index.js", ".git/config", ".GIT/config", "index.js\x00", "escape/global/demo/index.js", "..\\secrets.json"} {
		if _, err := m.ResolveAssetPath("demo", rel); !errors.Is(err, ErrForbiddenPath) {
			t.Fatalf("%s: %v", rel, err)
		}
	}
	for _, name := range []string{".", "..", "third-party/../demo", "-x", "demo/index.js"} {
		if _, err := m.Delete(name, false); !errors.Is(err, ErrInvalidName) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
func TestServerPlugins(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node unavailable")
	}
	ctx := t.Context()
	root := t.TempDir()
	m := NewServerPluginManager([]string{root}, true)
	t.Cleanup(func() { check(t, m.Stop(context.Background())) })
	check(t, m.Start(ctx))
	if m.Status().Running {
		t.Fatal("started empty host")
	}
	check(t, m.SetEnabled(ctx, false))
	for _, id := range []string{"cjs", "mjs"} {
		prefix := "module.exports = "
		if id == "mjs" {
			prefix = "export default "
		}
		write(t, filepath.Join(root, id, "index."+id), prefix+fmt.Sprintf(`{
 info:{id:%q,name:"Demo",description:"Test"},
 async init(router){
 console.log("starting "+this);
 const child=router.Router();
 child.get('/items/:id',(req,res)=>res.json([req.params.id,req.query.x,req.get('x-test'),req.path,req.originalUrl]));
 child.post('/items',(req,res)=>res.status(201).json(req.body));
 child.put('/items/:id',(req,res)=>res.set('X-Put','yes').send(req.params.id+req.body.name));
 child.delete('/items/:id',(req,res)=>res.status(204).end());
 child.get('/fail',(req,res,next)=>next(new Error("handled")));
 child.use((err,req,res,next)=>res.status(418).send(err.message));
 router.use('/v1',child);
 },
 async exit(){const fs=await import('node:fs/promises');await fs.writeFile(%q,'done')}
 }`, id, filepath.Join(root, id+".exit")))
	}
	write(t, filepath.Join(root, "invalid.js"), "module.exports={}")
	candidates, err := m.Discover()
	check(t, err)
	if len(candidates) != 3 {
		t.Fatal(candidates)
	}
	handler := m.ProxyHandler()
	request := func(method, path, body string, status int, want string) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Test", "ok")
		r.Header.Set("X-VoidWaifu-Plugin-Token", "wrong")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status || w.Body.String() != want {
			t.Fatalf("%s %s: %d %q %+v", method, path, w.Code, w.Body.String(), m.Status())
		}
	}
	check(t, m.Start(ctx))
	request("GET", "/api/plugins/cjs", "", 503, `{"error":"Service Unavailable"}`+"\n")
	check(t, m.SetEnabled(ctx, true))
	s := m.Status()
	if !s.Enabled || !s.Running || !s.NodeAvailable || len(s.Plugins) != 2 || len(s.Errors) != 1 || len(s.RecentLogs) < 2 {
		t.Fatal(s)
	}
	resp, err := http.Get(m.host.target.String() + "/__vw_internal/status")
	check(t, err)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatal(resp.Status)
	}
	request("GET", "/api/plugins/nope", "", 404, `{"error":"Not Found"}`+"\n")
	for _, id := range []string{"cjs", "mjs"} {
		base := "/api/plugins/" + id + "/v1/items"
		request("GET", base+"/42?x=a", "", 200, `["42","a","ok","/items/42","`+base+`/42?x=a"]`)
		request("POST", base, `{"a":1}`, 201, `{"a":1}`)
		request("PUT", base+"/42", `{"name":"b"}`, 200, "42b")
		request("DELETE", base+"/42", "", 204, "")
		request("GET", "/api/plugins/"+id+"/v1/fail", "", 418, "handled")
	}
	start := time.Now()
	check(t, m.Stop(ctx))
	if time.Since(start) > 150*time.Millisecond || m.Status().Running {
		t.Fatal("slow or failed shutdown")
	}
	for _, id := range []string{"cjs", "mjs"} {
		data, err := os.ReadFile(filepath.Join(root, id+".exit"))
		check(t, err)
		if string(data) != "done" {
			t.Fatal(id)
		}
	}
}

func TestStopDuringInit(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node unavailable")
	}
	root := t.TempDir()
	write(t, filepath.Join(root, "stuck.mjs"), `
 export const info={id:"stuck",name:"Stuck",description:"Test"};
 export async function init(){
 console.log("initializing");
 setInterval(()=>{},1000);
 await new Promise(()=>{});
 }`)
	m := NewServerPluginManager([]string{root}, true)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- m.Start(ctx) }()
	for len(m.Status().RecentLogs) == 0 {
		select {
		case err := <-result:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	start := time.Now()
	check(t, m.Stop(ctx))
	if time.Since(start) > 150*time.Millisecond {
		t.Fatal("shutdown blocked by startup")
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
