// Package update checks a GitHub repository's latest release, downloads the installer for this PC and
// hands it to a launcher. It is plain net/http, so it is testable anywhere; the Windows bits (running the
// installer, quitting the app) are passed in.
//
// What it protects against: it only talks to github.com hosts over https, refuses a download whose
// SHA-256 doesn't match the release's checksum file (and refuses a release that has none), and never runs
// anything it didn't just verify. It does not protect against someone who controls the GitHub repo itself.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Repo is "owner/name" of the GitHub repository whose releases are checked. The build sets it:
// -ldflags "-X noodle/internal/update.Repo=owner/name". Empty means this build can't check.
var Repo string

const apiBase = "https://api.github.com"

type Release struct {
	Tag     string `json:"tag"`
	Version string `json:"version"`
	Notes   string `json:"notes"`
	Page    string `json:"page"`
	Asset   string `json:"asset"` // download URL of the installer for this PC
	Size    int64  `json:"size"`
	SumsURL string `json:"-"`
	Name    string `json:"-"`
}

// Newer reports whether latest is a higher version than current. Versions look like 1.2.3 with an
// optional leading v. A suffix such as -dev or -abc123 marks a development build, which is older than
// the same number without one. Anything unparsable is never "newer".
func Newer(current, latest string) bool {
	c, ok1 := parse(current)
	l, ok2 := parse(latest)
	if !ok1 || !ok2 {
		return false
	}
	for i := 0; i < 3; i++ {
		if l.n[i] != c.n[i] {
			return l.n[i] > c.n[i]
		}
	}
	return c.pre != "" && l.pre == ""
}

type ver struct {
	n   [3]int
	pre string
}

var verRe = regexp.MustCompile(`^v?(\d+)(?:\.(\d+))?(?:\.(\d+))?(?:-([0-9A-Za-z.-]+))?(?:\+.*)?$`)

func parse(s string) (ver, bool) {
	m := verRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return ver{}, false
	}
	var v ver
	for i := 0; i < 3; i++ {
		if m[i+1] != "" {
			v.n[i], _ = strconv.Atoi(m[i+1])
		}
	}
	v.pre = m[4]
	return v, true
}

// AssetName is the installer file for a CPU architecture (runtime.GOARCH).
func AssetName(goarch string) string {
	if goarch == "arm64" {
		return "NoodleSetup-arm64.exe"
	}
	return "NoodleSetup.exe"
}

func hostOK(raw string, allowAny bool) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if allowAny { // tests only
		return true
	}
	h := strings.ToLower(u.Hostname())
	return u.Scheme == "https" && (h == "github.com" || strings.HasSuffix(h, ".github.com") || strings.HasSuffix(h, ".githubusercontent.com"))
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// Latest asks GitHub for the newest published release (drafts and pre-releases are ignored by the API).
func Latest(ctx context.Context, c *http.Client, base, repo, goarch string) (Release, error) {
	if !repoRe.MatchString(repo) {
		return Release{}, errors.New("this build doesn't know which GitHub repository to check")
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/repos/"+repo+"/releases/latest", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Noodle-for-Windows")
	resp, err := c.Do(req)
	if err != nil {
		return Release{}, fmt.Errorf("couldn't reach GitHub: %w", errors.Unwrap(err))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return Release{}, errors.New("no release found. The repository needs a published release, and must be public")
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		return Release{}, errors.New("GitHub is limiting requests right now. Try again in a little while")
	case resp.StatusCode != http.StatusOK:
		return Release{}, fmt.Errorf("GitHub answered %d", resp.StatusCode)
	}
	var gh struct {
		Tag    string `json:"tag_name"`
		Name   string `json:"name"`
		Body   string `json:"body"`
		URL    string `json:"html_url"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
			Size int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&gh); err != nil {
		return Release{}, errors.New("GitHub's answer wasn't readable")
	}
	r := Release{Tag: gh.Tag, Version: strings.TrimPrefix(gh.Tag, "v"), Notes: gh.Body, Page: gh.URL, Name: AssetName(goarch)}
	if len(r.Notes) > 4000 {
		r.Notes = r.Notes[:4000] + "…"
	}
	for _, a := range gh.Assets {
		switch a.Name {
		case r.Name:
			r.Asset, r.Size = a.URL, a.Size
		case r.Name + ".sha256":
			r.SumsURL = a.URL
		}
	}
	return r, nil
}

// Download fetches the installer to dest, checks it against the release's checksum, and only then keeps it.
func Download(ctx context.Context, c *http.Client, r Release, dest string, allowAny bool, progress func(done, total int64)) error {
	if r.Asset == "" {
		return fmt.Errorf("that release has no %s to download", r.Name)
	}
	if r.SumsURL == "" {
		return fmt.Errorf("that release has no %s.sha256 checksum, so Noodle won't install it automatically", r.Name)
	}
	if !hostOK(r.Asset, allowAny) || !hostOK(r.SumsURL, allowAny) {
		return errors.New("the download isn't on github.com, so Noodle won't use it")
	}
	want, err := fetchSum(ctx, c, r.SumsURL)
	if err != nil {
		return err
	}
	// The client's time limit covers the whole download, and 30 seconds isn't enough on a slow connection.
	dl := *c
	dl.Timeout = 15 * time.Minute
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, r.Asset, nil)
	req.Header.Set("User-Agent", "Noodle-for-Windows")
	resp, err := dl.Do(req)
	if err != nil {
		return fmt.Errorf("download failed: %w", errors.Unwrap(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: GitHub answered %d", resp.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	h := sha256.New()
	total := resp.ContentLength
	if total <= 0 {
		total = r.Size // what the release says, when the server doesn't
	}
	var done int64
	buf := make([]byte, 64<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				os.Remove(tmp)
				return fmt.Errorf("couldn't save the download: %w", werr)
			}
			h.Write(buf[:n])
			done += int64(n)
			if progress != nil {
				progress(done, total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			os.Remove(tmp)
			return fmt.Errorf("download interrupted: %w", rerr)
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		os.Remove(tmp)
		return errors.New("the download doesn't match its checksum, so it was thrown away")
	}
	os.Remove(dest)
	return os.Rename(tmp, dest)
}

func fetchSum(ctx context.Context, c *http.Client, u string) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("User-Agent", "Noodle-for-Windows")
	resp, err := c.Do(req)
	if err != nil {
		return "", fmt.Errorf("couldn't fetch the checksum: %w", errors.Unwrap(err))
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	f := strings.Fields(string(b)) // "<hex>  NoodleSetup.exe" (sha256sum style) or just "<hex>"
	if resp.StatusCode != http.StatusOK || len(f) == 0 || len(f[0]) != 64 {
		return "", errors.New("the release's checksum file isn't readable")
	}
	return strings.ToLower(f[0]), nil
}

// ---- The service the app and the settings window share ----

type Status struct {
	State    string   `json:"state"` // idle | checking | available | current | downloading | installing | error
	Current  string   `json:"current"`
	Latest   *Release `json:"latest,omitempty"`
	Progress float64  `json:"progress"` // 0..1 while downloading
	Error    string   `json:"error,omitempty"`
	Checked  string   `json:"checked,omitempty"` // when we last asked, RFC 3339
	Skipped  string   `json:"skipped,omitempty"`
	Enabled  bool     `json:"enabled"` // this build knows its repository
}

type Service struct {
	Repo, Current, Arch string
	Client              *http.Client
	API                 string // GitHub API root; tests point it at a fake
	AllowAnyHost        bool   // tests only
	Dir                 string // where installers are downloaded
	Skipped             func() string
	SetSkipped          func(string)
	Checked             func(time.Time)
	// Install runs a verified installer and must make the app quit. Windows-specific, so passed in.
	Install func(path string) error

	mu sync.Mutex
	st Status
}

func (s *Service) api() string {
	if s.API != "" {
		return s.API
	}
	return apiBase
}

func (s *Service) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	st.Current = s.Current
	st.Enabled = repoRe.MatchString(s.Repo)
	if s.Skipped != nil {
		st.Skipped = s.Skipped()
	}
	if st.State == "" {
		st.State = "idle"
	}
	return st
}

func (s *Service) set(f func(*Status)) {
	s.mu.Lock()
	f(&s.st)
	s.mu.Unlock()
}

// Check asks GitHub. A version the user chose to skip is reported as current unless manual is set
// (they pressed "Check for updates", so they want to hear about it).
func (s *Service) Check(ctx context.Context, manual bool) Status {
	if st := s.Status(); st.State == "checking" || st.State == "downloading" || st.State == "installing" {
		return st
	}
	s.set(func(st *Status) { st.State, st.Error = "checking", "" })
	r, err := Latest(ctx, s.client(), s.api(), s.Repo, s.Arch)
	now := time.Now()
	if s.Checked != nil && err == nil {
		s.Checked(now)
	}
	s.set(func(st *Status) {
		st.Checked = now.Format(time.RFC3339)
		switch {
		case err != nil:
			st.State, st.Error = "error", err.Error()
		case Newer(s.Current, r.Version):
			st.Latest = &r
			skipped := s.Skipped != nil && s.Skipped() == r.Version
			if skipped && !manual {
				st.State = "current"
			} else {
				st.State = "available"
			}
		default:
			st.State, st.Latest = "current", &r
		}
	})
	return s.Status()
}

func (s *Service) Skip() {
	st := s.Status()
	if st.Latest != nil && s.SetSkipped != nil {
		s.SetSkipped(st.Latest.Version)
	}
	s.set(func(st *Status) {
		if st.State == "available" {
			st.State = "current"
		}
	})
}

// Install downloads the available release, verifies it and hands it to Install. It runs on the caller's
// goroutine; poll Status for progress.
func (s *Service) InstallLatest(ctx context.Context) error { return s.InstallAfter(ctx, nil) }

// InstallAfter is InstallLatest with something to do first, such as opening the window that shows progress.
// Status already says "downloading" by then.
func (s *Service) InstallAfter(ctx context.Context, ready func()) error {
	r, err := s.claim()
	if err != nil {
		return err
	}
	if ready != nil {
		ready()
	}
	return s.install(ctx, r)
}

// StartInstall is InstallLatest in the background. Status already says "downloading" when it returns.
func (s *Service) StartInstall(ctx context.Context) error {
	r, err := s.claim()
	if err == nil {
		go s.install(ctx, r)
	}
	return err
}

// claim marks the available release as being downloaded, so that only one download ever runs.
func (s *Service) claim() (Release, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.State != "available" || s.st.Latest == nil {
		return Release{}, errors.New("there's no update to install. Check for updates first")
	}
	if s.Install == nil {
		return Release{}, errors.New("this build can't install updates")
	}
	s.st.State, s.st.Progress, s.st.Error = "downloading", 0, ""
	return *s.st.Latest, nil
}

func (s *Service) install(ctx context.Context, r Release) error {
	dest := filepath.Join(s.Dir, "NoodleSetup-"+r.Version+".exe")
	err := Download(ctx, s.client(), r, dest, s.AllowAnyHost, func(done, total int64) {
		if total > 0 {
			s.set(func(st *Status) { st.Progress = min(1, float64(done)/float64(total)) })
		}
	})
	if err != nil {
		s.set(func(st *Status) { st.State, st.Error = "error", err.Error() })
		return err
	}
	s.set(func(st *Status) { st.State, st.Progress = "installing", 1 })
	if err := s.Install(dest); err != nil {
		s.set(func(st *Status) { st.State, st.Error = "error", "Couldn't start the installer: "+err.Error() })
		return err
	}
	return nil
}
