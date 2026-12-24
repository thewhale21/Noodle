package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		cur, lat string
		want     bool
	}{
		{"0.2.0", "0.3.0", true}, {"0.3.0", "0.3.0", false}, {"0.3.1", "0.3.0", false},
		{"0.9.0", "0.10.0", true}, {"0.3.0", "v1.0.0", true}, {"1.0", "1.0.1", true},
		{"0.1.0-dev", "0.1.0", true}, {"0.3.0", "0.3.0-rc1", false}, {"0.0.0-abc1234", "0.1.0", true},
		{"dev", "1.0.0", false}, {"1.0.0", "garbage", false}, {"", "1.0.0", false},
	} {
		if got := Newer(c.cur, c.lat); got != c.want {
			t.Errorf("Newer(%q,%q)=%v want %v", c.cur, c.lat, got, c.want)
		}
	}
}

func TestHostOK(t *testing.T) {
	for u, want := range map[string]bool{
		"https://github.com/a/b/releases/download/v1/x.exe": true,
		"https://objects.githubusercontent.com/x":           true,
		"https://release-assets.githubusercontent.com/x":    true,
		"http://github.com/x":                               false,
		"https://github.com.evil.com/x":                     false,
		"https://evilgithub.com/x":                          false,
		"https://example.com/github.com":                    false,
		"https://api.github.com/x":                          true,
	} {
		if hostOK(u, false) != want {
			t.Errorf("%s: want %v", u, want)
		}
	}
}

func fakeGitHub(t *testing.T, payload []byte, sum string) (*httptest.Server, *int) {
	hits := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/repos/me/noodle/releases/latest":
			fmt.Fprintf(w, `{"tag_name":"v0.4.0","body":"Nicer things","html_url":"https://github.com/me/noodle/releases/v0.4.0","assets":[
			 {"name":"NoodleSetup.exe","browser_download_url":"%s/dl/NoodleSetup.exe","size":%d},
			 {"name":"NoodleSetup.exe.sha256","browser_download_url":"%s/dl/sum"}]}`, srv.URL, len(payload), srv.URL)
		case "/dl/NoodleSetup.exe":
			w.Write(payload)
		case "/dl/sum":
			fmt.Fprintf(w, "%s  NoodleSetup.exe\n", sum)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func sumOf(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func newSvc(t *testing.T, srv *httptest.Server, dir string) (*Service, *string) {
	skipped, installed := "", ""
	return &Service{
		Repo: "me/noodle", Current: "0.3.0", Arch: "amd64", API: srv.URL, AllowAnyHost: true, Dir: dir,
		Skipped: func() string { return skipped }, SetSkipped: func(v string) { skipped = v },
		Install: func(p string) error { installed = p; return nil },
	}, &installed
}

func TestCheckSkipAndInstall(t *testing.T) {
	payload := []byte(strings.Repeat("MZ-installer", 1000))
	srv, _ := fakeGitHub(t, payload, sumOf(payload))
	dir := t.TempDir()
	s, installed := newSvc(t, srv, dir)

	st := s.Check(context.Background(), false)
	if st.State != "available" || st.Latest.Version != "0.4.0" || st.Latest.Asset == "" || !st.Enabled {
		t.Fatalf("%+v", st)
	}
	s.Skip()
	if st := s.Check(context.Background(), false); st.State != "current" {
		t.Fatalf("a skipped version must stay quiet on the automatic check: %+v", st)
	}
	if st := s.Check(context.Background(), true); st.State != "available" {
		t.Fatalf("a manual check must still report it: %+v", st)
	}
	if err := s.InstallLatest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if *installed == "" || s.Status().State != "installing" {
		t.Fatalf("not handed to the installer: %q %s", *installed, s.Status().State)
	}
	b, _ := os.ReadFile(*installed)
	if string(b) != string(payload) || filepath.Dir(*installed) != dir {
		t.Fatal("wrong file kept")
	}
}

func TestChecksumMismatchIsRefused(t *testing.T) {
	payload := []byte(strings.Repeat("real", 2000))
	srv, _ := fakeGitHub(t, payload, sumOf([]byte("something else")))
	dir := t.TempDir()
	s, installed := newSvc(t, srv, dir)
	s.Check(context.Background(), true)
	if err := s.InstallLatest(context.Background()); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("want a checksum error, got %v", err)
	}
	if *installed != "" {
		t.Fatal("must not run an unverified installer")
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 0 {
		t.Fatalf("bad download left behind: %v", files)
	}
	if s.Status().State != "error" {
		t.Fatal("state")
	}
}

func TestNoUpdateAndErrors(t *testing.T) {
	srv, _ := fakeGitHub(t, []byte("x"), sumOf([]byte("x")))
	s, _ := newSvc(t, srv, t.TempDir())
	s.Current = "0.4.0"
	if st := s.Check(context.Background(), true); st.State != "current" {
		t.Fatalf("%+v", st)
	}
	if err := s.InstallLatest(context.Background()); err == nil {
		t.Fatal("nothing to install")
	}
	s.Repo = "not a repo"
	if st := s.Check(context.Background(), true); st.State != "error" || st.Enabled {
		t.Fatalf("%+v", st)
	}
	s.Repo, s.API = "me/missing", srv.URL
	if st := s.Check(context.Background(), true); st.State != "error" || !strings.Contains(st.Error, "public") {
		t.Fatalf("%+v", st)
	}
}

func TestMissingChecksumAssetRefused(t *testing.T) {
	r := Release{Name: "NoodleSetup.exe", Asset: "https://github.com/x/y/a.exe"}
	if err := Download(context.Background(), http.DefaultClient, r, filepath.Join(t.TempDir(), "a.exe"), false, nil); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("%v", err)
	}
}

func TestInstallSaysDownloadingAtOnceAndOnlyRunsOnce(t *testing.T) {
	payload := []byte(strings.Repeat("MZ-installer", 1000))
	srv, _ := fakeGitHub(t, payload, sumOf(payload))
	s, _ := newSvc(t, srv, t.TempDir())
	done, hold := make(chan struct{}), make(chan struct{})
	s.Install = func(string) error { <-hold; close(done); return nil }
	if s.StartInstall(context.Background()) == nil {
		t.Fatal("nothing has been checked yet")
	}
	s.Check(context.Background(), true)
	if err := s.StartInstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	seen, second := s.Status().State, s.StartInstall(context.Background())
	close(hold)
	<-done
	if (seen != "downloading" && seen != "installing") || second == nil {
		t.Fatalf("state %q, second try %v", seen, second)
	}
}
