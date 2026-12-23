package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// serve runs the service on two free ports until stop is called; stop returns what run returned.
func (b *box) serve() (public, internal string, stop func() error) {
	b.t.Helper()
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			b.t.Fatal(err)
		}
		return l
	}
	front, back := listen(), listen()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.run(ctx, front, back) }()
	b.t.Cleanup(cancel)
	return front.Addr().String(), back.Addr().String(), func() error { cancel(); return <-done }
}

func TestAStopCutsNoAnswer(t *testing.T) {
	b := setup(t)
	public, internal, stop := b.serve()
	// A request that waits for the database while the program is told to stop.
	other, err := openStore(b.path, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := other.Begin()
	if err != nil {
		t.Fatal(err)
	}
	r := ask{}.request()
	r.RequestURI, r.URL.Scheme, r.URL.Host = "", "http", public
	got := make(chan string, 1)
	go func() {
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			got <- err.Error()
			return
		}
		defer res.Body.Close()
		got <- fmt.Sprint(res.StatusCode)
	}()
	time.Sleep(300 * time.Millisecond)
	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	time.Sleep(300 * time.Millisecond)
	if _, err := net.DialTimeout("tcp", public, time.Second); err == nil {
		t.Error("a new connection was taken after the stop")
	}
	res, err := http.Get("http://" + internal + "/livez")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	_ = tx.Rollback()
	equal(t, "answer", <-got, "204")
	equal(t, "run", <-stopped, nil)
	equal(t, "counted", b.one("SELECT id_hash FROM installs"), idHash)
}

func TestTheSizeOfARequestIsLimited(t *testing.T) {
	b := publishing(t)
	public, _, stop := b.serve()
	r := with(ask{}.request(), "X-More", strings.Repeat("a", 16<<10))
	r.RequestURI, r.URL.Scheme, r.URL.Host = "", "http", public
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	equal(t, "headers", res.StatusCode, 431)

	// A body that says it is large, or that never ends, is not read on.
	put, _ := http.NewRequest("PUT", "http://"+public+"/v1/pushed/release", io.LimitReader(zeros{}, 1<<30))
	put.Header.Set("Authorization", "Bearer "+good())
	start := time.Now()
	if res, err := http.DefaultClient.Do(put); err == nil {
		res.Body.Close()
		equal(t, "body", res.StatusCode, 400)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the body was read for %s", took)
	}

	// Half a header, then silence: the connection ends after the time for a header.
	conn, err := net.Dial("tcp", public)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /v1/healthz HTTP/1.1\r\nHost: x\r\nX-Half:")
	start = time.Now()
	_ = conn.SetReadDeadline(start.Add(15 * time.Second))
	_, _ = io.ReadAll(bufio.NewReader(conn))
	if took := time.Since(start); took < 3*time.Second || took > 9*time.Second {
		t.Fatalf("the connection stayed for %s", took)
	}
	equal(t, "stop", stop(), nil)
	equal(t, "rows", b.rows(installs), []string{})
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { return len(p), nil }

// The program itself: what the pod sees when the restore brought nothing.
func TestTheProgramStopsWithOneLineWhenThereIsNoDatabase(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "apps.yaml")
	if err := os.WriteFile(config, []byte(twoApps), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-db", filepath.Join(dir, "none.db"), "-config", config)
	cmd.Env = []string{"RUN_MAIN=1", "ID_SECRET=secret", "MASTER_PROXCLOUD=" + master, "MASTER_OTHER=" + otherMaster, "POSTHOG_KEY=phc_test", "FIRST_START=2020-01-01"}
	out, err := cmd.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || strings.Count(string(out), "\n") != 1 || !strings.Contains(string(out), "FIRST_START") {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestMain(m *testing.M) {
	if os.Getenv("RUN_MAIN") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

// The SQLite driver is made with one version of its C library, and says that no other is safe.
func TestTheDriverHasTheLibraryItNames(t *testing.T) {
	list := func(format, module string) string {
		out, err := exec.Command("go", "list", "-m", "-f", format, module).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	want, err := os.ReadFile(filepath.Join(list("{{.Dir}}", "modernc.org/sqlite"), "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if have := list("{{.Path}} {{.Version}}", "modernc.org/libc"); !strings.Contains(string(want), "\t"+have+"\n") {
		t.Fatalf("%s is not what modernc.org/sqlite names", have)
	}
}
