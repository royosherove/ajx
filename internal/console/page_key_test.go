package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/util"
)

// A browser sends the console's cookie to every server on 127.0.0.1 that the
// person visits, so whoever reads it there must not be able to act with it.
func TestTheCookieOpensFilesAndNothingElse(t *testing.T) {
	ts := newTestServer(t, "0")
	key := util.S(ts.s.info["token"])
	status, headers, body := ts.request("/api/session", M{}, true, nil)
	if status != 200 || strings.Contains(string(body), key) {
		t.Fatalf("session %d", status)
	}
	cookie := strings.Split(headers.Get("Set-Cookie"), ";")[0]
	name, value, _ := strings.Cut(cookie, "=")
	if name != "ajx_console_"+py(ts.s.info["port"]) || value == "" || value == key {
		t.Fatal("the cookie must hold a value of its own")
	}
	sp, _ := load(ts.trial)
	folder := filepath.Join(outputDir(ts.trial, sp), "runs", "demo-r1")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(name, text string) {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("report.html", "<p>report</p>")
	if status, _, body := ts.request("/files/runs/demo-r1/report.html", nil, false, map[string]string{"Cookie": cookie}); status != 200 || string(body) != "<p>report</p>" {
		t.Fatalf("a report opened from the page: %d %s", status, body)
	}
	before, _ := os.ReadFile(ts.trial)
	for _, h := range []map[string]string{{"Cookie": cookie}, {"X-AJX-Token": value}, {"Cookie": cookie, "X-AJX-Token": value}} {
		for _, path := range []string{"session", "ticket", "check", "start", "stop", "again", "restart", "shutdown", "stages",
			"report", "export", "plan/preview", "plan/save", "prompt", "settings", "trial-text", "fresh-output",
			"add-attempt", "message"} {
			if status, _, _ := ts.request("/api/"+path, M{"text": "x"}, false, h); status != 403 {
				t.Errorf("POST %s with the cookie's value: %d", path, status)
			}
		}
		for _, path := range []string{"ping", "state", "trial-text"} {
			if status, _, _ := ts.request("/api/"+path, nil, false, h); status != 403 {
				t.Errorf("GET %s with the cookie's value: %d", path, status)
			}
		}
	}
	if status, _, _ := ts.request("/api/session", M{"ticket": value}, false, nil); status != 410 {
		t.Errorf("the cookie's value as a ticket: %d", status)
	}
	if after, _ := os.ReadFile(ts.trial); string(after) != string(before) {
		t.Fatal("the trial changed")
	}
	// A file can hold a key: this console's anywhere, or another's in its record and its link (a trial
	// made in a worker's workspace has a console of its own). The page's own links open it without the key.
	other := strings.Repeat("k", 31) + "-"
	logs := filepath.Join(StateDir(ts.trial), "logs")
	for _, dir := range []string{logs, filepath.Join(folder, "t", ".ajx-console")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put("state.json", `{"paths": {"workspace": "`+folder+`"}}`)
	put("t/.ajx-console/server.json", "{\n  \"token\": \""+other+"\",\n  \"url\": \"http://127.0.0.1:1/#token="+other+"\"\n}")
	put("copy.txt", "x"+key+`x {\"token\": \"`+other+`\"} &quot;token&quot;: &quot;`+other+"&quot; #token="+other+"&tab=results"+
		`\&quot;token\&quot;: \&quot;`+other+`\&quot; {'token': '`+other+`'} &#x27;token&#x27;: &#x27;`+other+"&#x27; X-AJX-Token: "+other+" _http://x/#token="+other+"_ #token="+other)
	put("plain.txt", `{"token": "short", "x": "`+other+`"} #token=`+other+other)
	if err := os.WriteFile(filepath.Join(logs, "1.log"), []byte("AJX Console: http://127.0.0.1:1/#token="+other+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/files/runs/demo-r1/t/.ajx-console/server.json", "/workspace/demo-r1/t/.ajx-console/server.json",
		"/files/runs/demo-r1/copy.txt", "/workspace/demo-r1/copy.txt", "/logs/1.log"} {
		status, _, body := ts.request(path, nil, false, map[string]string{"Cookie": cookie})
		if status != 200 || strings.Contains(string(body), key) || strings.Contains(string(body), other) || !strings.Contains(string(body), "(key hidden)") {
			t.Errorf("%s with the cookie: %d", path, status)
		}
		if _, _, body := ts.request(path, nil, true, nil); strings.Contains(string(body), "(key hidden)") {
			t.Errorf("%s with the key is not the file itself", path)
		}
	}
	if _, _, body := ts.request("/workspace/demo-r1/plain.txt", nil, false, map[string]string{"Cookie": cookie}); strings.Contains(string(body), "hidden") {
		t.Errorf("no key in it, but changed: %s", body)
	}
}

func TestAOneTimeLinkOpensThePageOnce(t *testing.T) {
	ts := newTestServer(t, "0")
	key := util.S(ts.s.info["token"])
	link := browserLink(ts.s.info)
	_, ticket, ok := strings.Cut(link, "/#ticket=")
	if !ok || ticket == "" || strings.Contains(link, key) {
		t.Fatal("the browser's link must carry a ticket and not the key")
	}
	if status, _, _ := ts.request("/api/state", nil, false, map[string]string{"X-AJX-Token": ticket}); status != 403 {
		t.Fatalf("a ticket is no key: %d", status)
	}
	status, headers, raw := ts.request("/api/session", M{"ticket": ticket}, false, nil)
	if status != 200 || decode(t, raw)["token"] != key || headers.Get("Set-Cookie") == "" {
		t.Fatalf("first use: %d", status)
	}
	if status, _, raw := ts.request("/api/session", M{"ticket": ticket}, false, nil); status != 410 || strings.Contains(string(raw), key) {
		t.Fatalf("second use: %d", status)
	}
	// A tab that has the key already stays in, whatever its link says.
	if status, _, _ := ts.request("/api/session", M{"ticket": ticket}, true, nil); status != 200 {
		t.Fatalf("a used ticket beside the key: %d", status)
	}
	old := ts.s.app.newTicket()
	ts.s.app.ticketMu.Lock()
	ts.s.app.tickets[old] = time.Now().Add(-time.Second)
	ts.s.app.ticketMu.Unlock()
	if status, _, _ := ts.request("/api/session", M{"ticket": old}, false, nil); status != 410 {
		t.Fatalf("an old ticket: %d", status)
	}
	for _, bad := range []any{nil, "", 1, []any{}, M{}} {
		if status, _, _ := ts.request("/api/session", M{"ticket": bad}, false, nil); status != 403 {
			t.Fatalf("ticket %v: %d", bad, status)
		}
	}
	// An older console knows no tickets: no link, rather than one with the key.
	info := util.Copy(ts.s.info)
	info["token"] = "not-its-key"
	if browserLink(info) != "" {
		t.Fatal("no ticket, no link")
	}
}

// What the browser's command line shows: other users of the machine can read it.
func TestTheBrowsersCommandLineHoldsNoKey(t *testing.T) {
	d := newDemo(t, "0")
	var opened []string
	real := openBrowser
	openBrowser = func(link string) { opened = append(opened, link) }
	t.Cleanup(func() { openBrowser = real })
	info, err := OpenConsole(d.trial, OpenOpts{OpenBrowser: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = StopConsole(d.trial) })
	again, err := OpenConsole(d.trial, OpenOpts{OpenBrowser: true})
	if err != nil {
		t.Fatal(err)
	}
	other := newDemo(t, "0") // a console kept in the terminal opens the browser itself
	done := make(chan error, 1)
	go func() {
		done <- Serve(other.trial, ServeOpts{Idle: 300 * time.Millisecond, OpenBrowser: true, Foreground: true,
			Announce: func(link string) { info["served"] = link }})
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if again["url"] != info["url"] || !strings.HasSuffix(util.S(info["url"]), "/#token="+util.S(info["token"])) {
		t.Fatal("the printed link stays the same and works by hand")
	}
	if len(opened) != 3 || opened[0] == opened[1] {
		t.Fatalf("opened %d links", len(opened))
	}
	_, served, _ := strings.Cut(util.S(info["served"]), "/#token=")
	for _, link := range opened {
		if !strings.Contains(link, "/#ticket=") || strings.Contains(link, util.S(info["token"])) || strings.Contains(link, served) {
			t.Fatal("the browser got the key on its command line")
		}
	}
}
