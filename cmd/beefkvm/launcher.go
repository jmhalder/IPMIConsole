// Connection manager ("launcher mode").
//
// Started with no arguments, beefkvm opens a small local web UI in its own
// app window where you keep a list of BMC connections (host, port, user,
// optional separate IPMI login), trust each BMC's certificate on first use,
// and optionally remember passwords in the OS credential store (Windows
// Credential Manager). Connecting re-executes this same binary in console
// mode with the credentials passed through the environment, waits for it to
// come up, then opens the console in another app window. Each BMC gets its
// own process, so several consoles can be open side by side, and closing a
// console window ends that BMC session (unless virtual media is mounted).
package main

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zheng1/beefkvm/internal/apcp"
	"github.com/zheng1/beefkvm/internal/tlsdial"
)

//go:embed launcherweb
var launcherFS embed.FS

// launcherAddr is fixed so a second double-click finds the running instance
// and just brings up its window instead of starting another manager.
const launcherAddr = "127.0.0.1:47068"

const appName = "IPMIConsole"

func launcherRequested() bool {
	if len(os.Args) > 1 {
		return os.Args[1] == "--gui" || os.Args[1] == "-gui"
	}
	return os.Getenv("BMC_HOST") == ""
}

type profile struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	IPMIMode string `json:"ipmiMode"` // "same" (default), "separate", "off"
	IPMIUser string `json:"ipmiUser,omitempty"`
	Res      string `json:"res,omitempty"`
	Pin      string `json:"pin,omitempty"`
	PinInfo  string `json:"pinInfo,omitempty"` // subject / expiry seen when trusted
}

func (p *profile) normalize() {
	p.Name = strings.TrimSpace(p.Name)
	p.Host = strings.TrimSpace(p.Host)
	p.User = strings.TrimSpace(p.User)
	p.IPMIUser = strings.TrimSpace(p.IPMIUser)
	if p.Port <= 0 || p.Port > 65535 {
		p.Port = 2068
	}
	if p.Name == "" {
		p.Name = p.Host
	}
	switch p.IPMIMode {
	case "same", "separate", "off":
	default:
		p.IPMIMode = "same"
	}
	if !regexp.MustCompile(`^\d{3,4}x\d{3,4}$`).MatchString(p.Res) {
		p.Res = "1024x768"
	}
}

type session struct {
	ProfileID string    `json:"profileId"`
	Name      string    `json:"name"`
	Host      string    `json:"host"`
	State     string    `json:"state"` // connecting | running | failed
	Error     string    `json:"error,omitempty"`
	ErrorKind string    `json:"errorKind,omitempty"` // pin | auth | network | other
	Started   time.Time `json:"started"`
	LogPath   string    `json:"logPath"`

	url  string
	cmd  *exec.Cmd
	done chan struct{}
}

type launcher struct {
	mu       sync.Mutex
	dataDir  string
	profiles []profile
	sessions map[string]*session
	token    string
	lastPing time.Time
	exe      string
	log      *log.Logger
}

func runLauncher() {
	dataDir := appDataDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "logs"), 0o700); err != nil {
		fatalDialog("Cannot create data folder %s: %v", dataDir, err)
	}
	logf, err := os.OpenFile(filepath.Join(dataDir, "logs", "manager.log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fatalDialog("Cannot open log: %v", err)
	}
	logger := log.New(io.MultiWriter(logf, os.Stderr), "", log.LstdFlags)

	ln, err := net.Listen("tcp", launcherAddr)
	if err != nil {
		// Most likely another manager is already running: show its window.
		if tok, rerr := os.ReadFile(filepath.Join(dataDir, "manager.token")); rerr == nil {
			logger.Printf("manager already running; opening its window")
			if oerr := openAppWindow(managerURL(strings.TrimSpace(string(tok))), dataDir, 1000, 780); oerr == nil {
				return
			}
		}
		fatalDialog("Port %s is in use by another program: %v", launcherAddr, err)
	}

	exe, err := os.Executable()
	if err != nil {
		fatalDialog("Cannot locate own executable: %v", err)
	}
	l := &launcher{
		dataDir:  dataDir,
		sessions: map[string]*session{},
		token:    randomHex(32),
		lastPing: time.Now(),
		exe:      exe,
		log:      logger,
	}
	if err := l.loadProfiles(); err != nil {
		logger.Printf("profiles: %v (starting with an empty list)", err)
	}
	_ = os.WriteFile(filepath.Join(dataDir, "manager.token"), []byte(l.token), 0o600)

	mux := http.NewServeMux()
	sub, _ := fs.Sub(launcherFS, "launcherweb")
	files := http.FileServer(http.FS(sub))
	mux.Handle("/", l.guard(false, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		files.ServeHTTP(w, r)
	})))
	mux.Handle("/api/state", l.guard(false, http.HandlerFunc(l.handleState)))
	mux.Handle("/api/log", l.guard(false, http.HandlerFunc(l.handleLog)))
	mux.Handle("/api/ping", l.guard(true, http.HandlerFunc(l.handlePing)))
	mux.Handle("/api/profile/save", l.guard(true, http.HandlerFunc(l.handleSave)))
	mux.Handle("/api/profile/delete", l.guard(true, http.HandlerFunc(l.handleDelete)))
	mux.Handle("/api/profile/trust", l.guard(true, http.HandlerFunc(l.handleTrust)))
	mux.Handle("/api/profile/forget-pin", l.guard(true, http.HandlerFunc(l.handleForgetPin)))
	mux.Handle("/api/fetch-pin", l.guard(true, http.HandlerFunc(l.handleFetchPin)))
	mux.Handle("/api/connect", l.guard(true, http.HandlerFunc(l.handleConnect)))
	mux.Handle("/api/session/open", l.guard(true, http.HandlerFunc(l.handleSessionOpen)))
	mux.Handle("/api/session/stop", l.guard(true, http.HandlerFunc(l.handleSessionStop)))
	mux.Handle("/api/import-jnlp", l.guard(true, http.HandlerFunc(l.handleImportJNLP)))
	mux.Handle("/api/quit", l.guard(true, http.HandlerFunc(l.handleQuit)))

	go l.exitWhenAbandoned()

	logger.Printf("manager listening on http://%s (data in %s)", launcherAddr, dataDir)
	if os.Getenv("IPMICONSOLE_NO_WINDOW") == "" {
		go func() {
			if err := openAppWindow(managerURL(l.token), dataDir, 1000, 780); err != nil {
				logger.Printf("open window: %v — browse to %s", err, managerURL(l.token))
			}
		}()
	} else {
		logger.Printf("manager URL: %s", managerURL(l.token))
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	if err := srv.Serve(ln); err != nil {
		logger.Fatal(err)
	}
}

func managerURL(token string) string { return "http://" + launcherAddr + "/?t=" + token }

// guard enforces: Host header is exactly our loopback address (defeats DNS
// rebinding), the session token is present (query on first load, then an
// HttpOnly SameSite=Strict cookie), and for state-changing calls a POST with
// a custom header, which a cross-site page cannot send without a CORS
// preflight we never approve.
func (l *launcher) guard(mutating bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != launcherAddr {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		ok := false
		if q := r.URL.Query().Get("t"); q != "" && subtle.ConstantTimeCompare([]byte(q), []byte(l.token)) == 1 {
			ok = true
			http.SetCookie(w, &http.Cookie{Name: "ipmiconsole", Value: l.token, Path: "/",
				HttpOnly: true, SameSite: http.SameSiteStrictMode})
		} else if c, err := r.Cookie("ipmiconsole"); err == nil &&
			subtle.ConstantTimeCompare([]byte(c.Value), []byte(l.token)) == 1 {
			ok = true
		}
		if !ok {
			http.Error(w, "This page needs the link the app opened. Close it and start IPMI Console again.", http.StatusUnauthorized)
			return
		}
		if mutating && (r.Method != http.MethodPost || r.Header.Get("X-IPMIConsole") != "1") {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---- persistence ----

func appDataDir() string {
	if d := os.Getenv("IPMICONSOLE_DATA"); d != "" {
		return d
	}
	base, err := os.UserConfigDir() // %AppData% on Windows
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, appName)
}

func (l *launcher) profilesPath() string { return filepath.Join(l.dataDir, "connections.json") }

func (l *launcher) loadProfiles() error {
	b, err := os.ReadFile(l.profilesPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var ps []profile
	if err := json.Unmarshal(b, &ps); err != nil {
		return err
	}
	for i := range ps {
		ps[i].normalize()
	}
	l.profiles = ps
	return nil
}

// saveProfilesLocked writes atomically. Passwords never go in this file.
func (l *launcher) saveProfilesLocked() error {
	sort.SliceStable(l.profiles, func(i, j int) bool {
		return strings.ToLower(l.profiles[i].Name) < strings.ToLower(l.profiles[j].Name)
	})
	b, _ := json.MarshalIndent(l.profiles, "", "  ")
	tmp := l.profilesPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, l.profilesPath())
}

func (l *launcher) findLocked(id string) (int, *profile) {
	for i := range l.profiles {
		if l.profiles[i].ID == id {
			return i, &l.profiles[i]
		}
	}
	return -1, nil
}

func credTarget(id, which string) string { return appName + "/" + id + "/" + which }

// ---- handlers ----

type profileView struct {
	profile
	SavedPass     bool `json:"savedPass"`
	SavedIPMIPass bool `json:"savedIpmiPass"`
}

func (l *launcher) handleState(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	views := make([]profileView, 0, len(l.profiles))
	for _, p := range l.profiles {
		v := profileView{profile: p}
		v.SavedPass = credExists(credTarget(p.ID, "bmc"))
		v.SavedIPMIPass = credExists(credTarget(p.ID, "ipmi"))
		views = append(views, v)
	}
	sess := make([]*session, 0, len(l.sessions))
	for _, s := range l.sessions {
		sess = append(sess, s)
	}
	l.mu.Unlock()
	sort.Slice(sess, func(i, j int) bool { return sess[i].Started.Before(sess[j].Started) })
	writeJSON(w, map[string]any{
		"profiles":  views,
		"sessions":  sess,
		"credStore": credStoreAvailable(),
		"credName":  credStoreName(),
		"version":   version,
		"dataDir":   l.dataDir,
		"logDir":    filepath.Join(l.dataDir, "logs"),
	})
}

func (l *launcher) handlePing(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	l.lastPing = time.Now()
	l.mu.Unlock()
	writeJSON(w, map[string]any{"ok": true})
}

type saveReq struct {
	Profile      profile `json:"profile"`
	Password     string  `json:"password"`
	IPMIPassword string  `json:"ipmiPassword"`
	Remember     bool    `json:"remember"`
}

func (l *launcher) handleSave(w http.ResponseWriter, r *http.Request) {
	var req saveReq
	if !decodeBody(w, r, &req) {
		return
	}
	p := req.Profile
	p.normalize()
	if p.Host == "" {
		jsonError(w, http.StatusBadRequest, "other", "Enter the BMC's IP address or hostname.")
		return
	}
	if p.User == "" {
		jsonError(w, http.StatusBadRequest, "other", "Enter a username.")
		return
	}
	l.mu.Lock()
	if p.ID == "" {
		p.ID = randomHex(8)
	} else if _, old := l.findLocked(p.ID); old != nil {
		// Host changes invalidate the trusted certificate.
		if !strings.EqualFold(old.Host, p.Host) || old.Port != p.Port {
			p.Pin, p.PinInfo = "", ""
		} else {
			p.Pin, p.PinInfo = old.Pin, old.PinInfo
		}
	} else {
		p.Pin, p.PinInfo = "", ""
	}
	if i, _ := l.findLocked(p.ID); i >= 0 {
		l.profiles[i] = p
	} else {
		l.profiles = append(l.profiles, p)
	}
	err := l.saveProfilesLocked()
	l.mu.Unlock()
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "other", "Could not save: "+err.Error())
		return
	}

	// Credentials: remember=true stores whatever was typed (leaving an
	// already-saved one alone when the box is blank); remember=false wipes.
	var credErr error
	if credStoreAvailable() {
		if req.Remember {
			if req.Password != "" {
				credErr = errors.Join(credErr, credWrite(credTarget(p.ID, "bmc"), p.User, req.Password))
			}
			if p.IPMIMode == "separate" && req.IPMIPassword != "" {
				credErr = errors.Join(credErr, credWrite(credTarget(p.ID, "ipmi"), p.IPMIUser, req.IPMIPassword))
			}
			if p.IPMIMode != "separate" {
				_ = credDelete(credTarget(p.ID, "ipmi"))
			}
		} else {
			_ = credDelete(credTarget(p.ID, "bmc"))
			_ = credDelete(credTarget(p.ID, "ipmi"))
		}
	}
	resp := map[string]any{"profile": p}
	if credErr != nil {
		resp["warning"] = "Saved, but the password could not be stored: " + credErr.Error()
	}
	writeJSON(w, resp)
}

func (l *launcher) handleDelete(w http.ResponseWriter, r *http.Request) {
	var req struct{ ID string }
	if !decodeBody(w, r, &req) {
		return
	}
	l.stopSession(req.ID)
	l.mu.Lock()
	if i, _ := l.findLocked(req.ID); i >= 0 {
		l.profiles = append(l.profiles[:i], l.profiles[i+1:]...)
	}
	err := l.saveProfilesLocked()
	l.mu.Unlock()
	_ = credDelete(credTarget(req.ID, "bmc"))
	_ = credDelete(credTarget(req.ID, "ipmi"))
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "other", err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (l *launcher) handleForgetPin(w http.ResponseWriter, r *http.Request) {
	var req struct{ ID string }
	if !decodeBody(w, r, &req) {
		return
	}
	l.mu.Lock()
	if _, p := l.findLocked(req.ID); p != nil {
		p.Pin, p.PinInfo = "", ""
	}
	err := l.saveProfilesLocked()
	l.mu.Unlock()
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "other", err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// handleFetchPin reads the BMC's certificate fingerprint for the user to
// confirm. It does not log in.
func (l *launcher) handleFetchPin(w http.ResponseWriter, r *http.Request) {
	var req struct{ ID string }
	if !decodeBody(w, r, &req) {
		return
	}
	l.mu.Lock()
	_, p := l.findLocked(req.ID)
	var host string
	var port int
	if p != nil {
		host, port = p.Host, p.Port
	}
	l.mu.Unlock()
	if p == nil {
		jsonError(w, http.StatusNotFound, "other", "Unknown connection.")
		return
	}
	l.mu.Lock()
	busy := l.sessions[req.ID] != nil
	l.mu.Unlock()
	if busy {
		jsonError(w, http.StatusConflict, "other", "Disconnect this BMC first.")
		return
	}
	fp, info, err := fetchPin(host, port)
	if err != nil {
		jsonError(w, http.StatusBadGateway, "network", fmt.Sprintf("Could not read the certificate from %s:%d: %v", host, port, err))
		return
	}
	writeJSON(w, map[string]any{"fingerprint": fp, "info": info})
}

func (l *launcher) handleTrust(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID, Fingerprint, Info string
	}
	if !decodeBody(w, r, &req) {
		return
	}
	fp := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(req.Fingerprint), ":", ""))
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(fp) {
		jsonError(w, http.StatusBadRequest, "other", "That is not a SHA-256 fingerprint.")
		return
	}
	l.mu.Lock()
	_, p := l.findLocked(req.ID)
	if p != nil {
		p.Pin, p.PinInfo = fp, req.Info
	}
	err := l.saveProfilesLocked()
	l.mu.Unlock()
	if p == nil {
		jsonError(w, http.StatusNotFound, "other", "Unknown connection.")
		return
	}
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "other", err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

type connectReq struct {
	ID           string `json:"id"`
	Password     string `json:"password"`
	IPMIPassword string `json:"ipmiPassword"`
}

func (l *launcher) handleConnect(w http.ResponseWriter, r *http.Request) {
	var req connectReq
	if !decodeBody(w, r, &req) {
		return
	}
	l.mu.Lock()
	_, pp := l.findLocked(req.ID)
	var p profile
	if pp != nil {
		p = *pp
	}
	existing := l.sessions[req.ID]
	l.mu.Unlock()
	if pp == nil {
		jsonError(w, http.StatusNotFound, "other", "Unknown connection — save it first.")
		return
	}
	if existing != nil && existing.State != "failed" {
		_ = openAppWindow(existing.url, l.dataDir, 1100, 860)
		writeJSON(w, map[string]any{"ok": true, "reopened": true})
		return
	}
	if p.Pin == "" {
		jsonError(w, http.StatusConflict, "needPin", "This BMC's certificate hasn't been trusted yet.")
		return
	}
	pass := req.Password
	if pass == "" {
		pass, _ = credRead(credTarget(p.ID, "bmc"))
	}
	if pass == "" {
		jsonError(w, http.StatusBadRequest, "needPassword", "Enter the password.")
		return
	}
	ipmiUser, ipmiPass := "", ""
	switch p.IPMIMode {
	case "same":
		ipmiUser, ipmiPass = p.User, pass
	case "separate":
		ipmiUser, ipmiPass = p.IPMIUser, req.IPMIPassword
		if ipmiPass == "" {
			ipmiPass, _ = credRead(credTarget(p.ID, "ipmi"))
		}
		if ipmiUser == "" || ipmiPass == "" {
			jsonError(w, http.StatusBadRequest, "needIpmiPassword", "Enter the IPMI password (or set IPMI to “same as console”).")
			return
		}
	}

	s, err := l.startSession(p, pass, ipmiUser, ipmiPass)
	if err != nil {
		var se *sessionError
		if errors.As(err, &se) {
			jsonError(w, http.StatusBadGateway, se.kind, se.msg)
		} else {
			kind, msg := classifyFailure(err.Error())
			jsonError(w, http.StatusBadGateway, kind, msg)
		}
		return
	}
	if err := openAppWindow(s.url, l.dataDir, 1100, 860); err != nil {
		l.log.Printf("open console window: %v", err)
		writeJSON(w, map[string]any{"ok": true, "url": s.url, "warning": "Connected, but no browser window could be opened: " + err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (l *launcher) handleSessionOpen(w http.ResponseWriter, r *http.Request) {
	var req struct{ ID string }
	if !decodeBody(w, r, &req) {
		return
	}
	l.mu.Lock()
	s := l.sessions[req.ID]
	l.mu.Unlock()
	if s == nil || s.State != "running" {
		jsonError(w, http.StatusNotFound, "other", "Not connected.")
		return
	}
	if err := openAppWindow(s.url, l.dataDir, 1100, 860); err != nil {
		jsonError(w, http.StatusInternalServerError, "other", err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (l *launcher) handleSessionStop(w http.ResponseWriter, r *http.Request) {
	var req struct{ ID string }
	if !decodeBody(w, r, &req) {
		return
	}
	l.stopSession(req.ID)
	writeJSON(w, map[string]any{"ok": true})
}

func (l *launcher) handleLog(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	var path string
	l.mu.Lock()
	if s := l.sessions[id]; s != nil {
		path = s.LogPath
	} else if id == "manager" {
		path = filepath.Join(l.dataDir, "logs", "manager.log")
	} else if _, p := l.findLocked(id); p != nil {
		path = filepath.Join(l.dataDir, "logs", safeName(p.Name)+".log")
	}
	l.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if path == "" {
		http.Error(w, "no log", http.StatusNotFound)
		return
	}
	w.Write([]byte(tailFile(path, 256<<10)))
}

func (l *launcher) handleQuit(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"ok": true})
	go func() {
		time.Sleep(200 * time.Millisecond)
		l.shutdown()
	}()
}

func (l *launcher) shutdown() {
	l.mu.Lock()
	ids := make([]string, 0, len(l.sessions))
	for id := range l.sessions {
		ids = append(ids, id)
	}
	l.mu.Unlock()
	for _, id := range ids {
		l.stopSession(id)
	}
	_ = os.Remove(filepath.Join(l.dataDir, "manager.token"))
	l.log.Printf("manager exiting")
	os.Exit(0)
}

// exitWhenAbandoned quits once the manager window has been closed (no ping)
// and every console session has ended on its own.
func (l *launcher) exitWhenAbandoned() {
	for range time.Tick(5 * time.Second) {
		l.mu.Lock()
		idle := time.Since(l.lastPing) > 30*time.Second
		live := 0
		for _, s := range l.sessions {
			if s.State != "failed" {
				live++
			}
		}
		l.mu.Unlock()
		if idle && live == 0 {
			l.shutdown()
		}
	}
}

// ---- sessions ----

func (l *launcher) startSession(p profile, pass, ipmiUser, ipmiPass string) (*session, error) {
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	token := randomHex(32)
	listen := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	logPath := filepath.Join(l.dataDir, "logs", safeName(p.Name)+".log")
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(logf, "=== %s  %s → %s:%d (user %s, ipmi %s) ===\n",
		time.Now().Format(time.RFC3339), p.Name, p.Host, p.Port, p.User, p.IPMIMode)

	args := []string{
		"--host", p.Host,
		"--port", strconv.Itoa(p.Port),
		"--listen", listen,
		"--res", p.Res,
		"--ipmi-user=" + ipmiUser, // explicit empty disables IPMI features
	}
	cmd := exec.Command(l.exe, args...)
	cmd.Env = append(filteredEnv(),
		"BMC_HOST="+p.Host,
		"BMC_USER="+p.User,
		"BMC_PASS="+pass,
		"BMC_PIN="+p.Pin,
		"BMC_IPMI_USER="+ipmiUser,
		"BMC_IPMI_PASS="+ipmiPass,
		"BEEFKVM_TOKEN="+token,
		"BEEFKVM_TITLE="+p.Name,
		"BEEFKVM_IDLE_EXIT=45s",
	)
	cmd.Stdout = logf
	cmd.Stderr = logf
	hideChildWindow(cmd)
	if err := cmd.Start(); err != nil {
		logf.Close()
		return nil, err
	}
	s := &session{
		ProfileID: p.ID, Name: p.Name, Host: p.Host,
		State: "connecting", Started: time.Now(), LogPath: logPath,
		url:  "http://" + listen + "/?t=" + token,
		cmd:  cmd,
		done: make(chan struct{}),
	}
	l.mu.Lock()
	l.sessions[p.ID] = s
	l.mu.Unlock()
	l.log.Printf("session %q: started pid %d on %s", p.Name, cmd.Process.Pid, listen)

	go func() {
		err := cmd.Wait()
		logf.Close()
		l.mu.Lock()
		if s.State == "connecting" {
			s.State = "failed"
			s.ErrorKind, s.Error = classifyFailure(lastFatal(logPath, err))
		} else if l.sessions[p.ID] == s {
			delete(l.sessions, p.ID)
		}
		l.mu.Unlock()
		l.log.Printf("session %q ended: %v", p.Name, err)
		close(s.done) // after State/Error are set, so waiters see them
	}()

	// The console only starts listening after the BMC login succeeds, so a
	// successful TCP connect to our local port means "ready".
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-s.done:
			l.mu.Lock()
			se := &sessionError{kind: s.ErrorKind, msg: s.Error}
			if l.sessions[p.ID] == s {
				delete(l.sessions, p.ID)
			}
			l.mu.Unlock()
			return nil, se
		default:
		}
		if c, err := net.DialTimeout("tcp", listen, 300*time.Millisecond); err == nil {
			c.Close()
			l.mu.Lock()
			s.State = "running"
			l.mu.Unlock()
			return s, nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	l.stopSession(p.ID)
	return nil, errors.New("timed out after 60s waiting for the BMC to accept the console session")
}

// sessionError is a console-process failure already classified for the UI.
type sessionError struct{ kind, msg string }

func (e *sessionError) Error() string { return e.msg }

func (l *launcher) stopSession(id string) {
	l.mu.Lock()
	s := l.sessions[id]
	delete(l.sessions, id)
	l.mu.Unlock()
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return
	}
	select {
	case <-s.done:
		return
	default:
	}
	_ = s.cmd.Process.Kill()
	select {
	case <-s.done:
	case <-time.After(3 * time.Second):
	}
	l.log.Printf("session %q stopped", s.Name)
}

// fetchPin performs the APCP session request then a TLS handshake without
// verification, returning the leaf certificate's SHA-256 and a short
// human-readable summary. Same exchange as `apcp-probe --learn-pin`.
func fetchPin(host string, port int) (string, string, error) {
	raw, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 10*time.Second)
	if err != nil {
		return "", "", err
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(20 * time.Second))
	var nonce [32]byte
	for i := range nonce {
		nonce[i] = byte(i)
	}
	req := apcp.SessionRequest{
		SessionType: byte(apcp.SessionTypeKVM),
		Field2:      2,
		Field3:      34,
		Capability:  5,
		Nonce:       nonce,
		NonceLen:    32,
	}
	if _, err := raw.Write(apcp.EncodeSessionRequest(req)); err != nil {
		return "", "", fmt.Errorf("send session request: %w", err)
	}
	buf := make([]byte, apcp.SessionRequestLen)
	if _, err := io.ReadFull(raw, buf); err != nil {
		return "", "", fmt.Errorf("read session setup (is this an Avocent KVM port?): %w", err)
	}
	setup, err := apcp.DecodeSessionSetup(buf)
	if err != nil {
		return "", "", err
	}
	if !setup.SupportsSSL() {
		return "", "", fmt.Errorf("BMC does not offer TLS (caps 0x%x)", setup.Capabilities)
	}
	fp, err := tlsdial.PinFromServer(raw, host)
	if err != nil {
		return "", "", err
	}
	info := ""
	if leaf := tlsdial.LastLeaf(); leaf != nil {
		info = fmt.Sprintf("%s · issued by %s · valid %s – %s",
			leaf.Subject.String(), leaf.Issuer.String(),
			leaf.NotBefore.Format("2006-01-02"), leaf.NotAfter.Format("2006-01-02"))
	}
	return fp, info, nil
}

// classifyFailure maps console-process errors to something the UI can act on.
func classifyFailure(msg string) (kind, friendly string) {
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, "pin mismatch"):
		return "pin", "The BMC's certificate is different from the one you trusted. If you reset or replaced the BMC, re-check its certificate; otherwise someone may be intercepting the connection.\n\n" + msg
	case strings.Contains(low, "login") || strings.Contains(low, "auth") || strings.Contains(low, "password") || strings.Contains(low, "denied"):
		return "auth", "The BMC rejected the login. Check the username and password.\n\n" + msg
	case strings.Contains(low, "timeout") || strings.Contains(low, "timed out") || strings.Contains(low, "refused") ||
		strings.Contains(low, "no such host") || strings.Contains(low, "unreachable") || strings.Contains(low, "dial"):
		return "network", "Could not reach the BMC. Check the address, port, and that this PC can reach the management network.\n\n" + msg
	}
	return "other", msg
}

// lastFatal pulls the most useful error line out of a console log.
func lastFatal(path string, waitErr error) string {
	text := tailFile(path, 16<<10)
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "beefkvm:") || strings.Contains(lines[i], "tlsdial:") {
			// Fatal messages can span lines (pin mismatch prints expected/got).
			return strings.TrimSpace(strings.Join(lines[i:], "\n"))
		}
	}
	if len(lines) > 0 && lines[len(lines)-1] != "" {
		return lines[len(lines)-1]
	}
	if waitErr != nil {
		return "console process exited: " + waitErr.Error()
	}
	return "console process exited"
}

// ---- JNLP import ----

var jnlpArg = regexp.MustCompile(`(?s)<argument>\s*(.*?)\s*</argument>`)

func (l *launcher) handleImportJNLP(w http.ResponseWriter, r *http.Request) {
	var req struct{ Text string }
	if !decodeBody(w, r, &req) {
		return
	}
	res := parseJNLP(req.Text)
	if res["host"] == "" {
		jsonError(w, http.StatusBadRequest, "other", "No ip= argument found — is this an Avocent kvm.jnlp or virtualmedia.jnlp?")
		return
	}
	writeJSON(w, res)
}

func parseJNLP(text string) map[string]string {
	out := map[string]string{"host": "", "port": "2068", "user": "", "password": "", "name": ""}
	for _, m := range jnlpArg.FindAllStringSubmatch(text, -1) {
		k, v, ok := strings.Cut(m[1], "=")
		if !ok {
			continue
		}
		v = htmlUnescape(v)
		switch strings.ToLower(k) {
		case "ip":
			out["host"] = v
		case "kmport", "port":
			if _, err := strconv.Atoi(v); err == nil {
				out["port"] = v
			}
		case "user":
			out["user"] = v
		case "passwd", "password":
			out["password"] = v
		case "title":
			out["name"] = strings.TrimSpace(strings.TrimLeft(v, "- "))
		}
	}
	if out["name"] == "" {
		out["name"] = out["host"]
	}
	return out
}

func htmlUnescape(s string) string {
	r := strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'", "&#39;", "'")
	return r.Replace(s)
}

// ---- helpers ----

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(v); err != nil {
		jsonError(w, http.StatusBadRequest, "other", "bad request: "+err.Error())
		return false
	}
	return true
}

func jsonError(w http.ResponseWriter, code int, kind, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": msg, "kind": kind})
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func safeName(s string) string {
	s = strings.Trim(unsafeChars.ReplaceAllString(s, "_"), "_.")
	if s == "" {
		s = "session"
	}
	return s
}

func tailFile(path string, max int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	if st.Size() > max {
		_, _ = f.Seek(st.Size()-max, io.SeekStart)
	}
	b, _ := io.ReadAll(f)
	return string(b)
}

// filteredEnv drops any BMC_*/BEEFKVM_* the manager itself inherited so a
// stray environment variable can't override a connection's settings.
func filteredEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		ku := strings.ToUpper(k)
		if strings.HasPrefix(ku, "BMC_") || strings.HasPrefix(ku, "BEEFKVM_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}
