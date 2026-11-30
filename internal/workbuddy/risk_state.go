package workbuddy

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	riskStateVersion = 1
	riskStateLimit   = 1 << 20
	riskAccountLimit = 4096
)

type riskAccount struct {
	State      string    `json:"state"`
	Reason     string    `json:"reason"`
	RecordedAt time.Time `json:"recorded_at"`
}

type riskDocument struct {
	Version  int                    `json:"version"`
	Accounts map[string]riskAccount `json:"accounts"`
	Active   bool                   `json:"active,omitempty"`
}

// riskState provides the last-hop admission linearization point. The caller
// releases this lock before invoking the host: an admitted operation can be in
// flight when a restriction is recorded, but subsequent admissions fail.
type riskState struct {
	mu         sync.Mutex
	path       string
	marker     string
	file       os.FileInfo
	markerFile os.FileInfo
	bad        bool
	doc        riskDocument
}

func newRiskState(configPath string) *riskState {
	r := &riskState{doc: riskDocument{Version: riskStateVersion, Accounts: make(map[string]riskAccount)}}
	if configPath == "" {
		// DefaultConfigPath is empty only for isolated Go test fixtures.
		return r
	}
	path, err := filepath.Abs(filepath.Join(filepath.Dir(configPath), "risk-state.json"))
	if err != nil {
		r.bad = true
		return r
	}
	r.path = path
	r.doc, r.file, err = readRiskDocument(path)
	if err != nil || r.doc.Active {
		// Only an explicitly initialized, clean document may be opened.
		// The durable active bit also detects unclean shutdown if the
		// ownership marker itself disappeared.
		r.bad = true
		return r
	}
	marker := path + ".active"
	f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		r.bad = true
		return r
	}
	r.marker = marker
	r.markerFile, err = f.Stat()
	if errors.Join(err, f.Sync(), f.Close(), syncRiskDirectory(path)) != nil || !r.integrityLocked() {
		r.bad = true
		return r
	}
	r.doc.Active = true
	r.bad = r.persistLocked() != nil
	return r
}

func readRiskDocument(path string) (riskDocument, os.FileInfo, error) {
	var doc riskDocument
	bad := errors.New("invalid WorkBuddy risk state")
	info, err := os.Lstat(path)
	if err != nil {
		return doc, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > riskStateLimit || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return doc, nil, bad
	}
	f, err := os.Open(path)
	if err != nil {
		return doc, nil, err
	}
	current, statErr := f.Stat()
	body, readErr := io.ReadAll(io.LimitReader(f, riskStateLimit+1))
	closeErr := f.Close()
	if err := errors.Join(statErr, readErr, closeErr); err != nil {
		return doc, nil, err
	}
	if !os.SameFile(info, current) || len(body) > riskStateLimit {
		return doc, nil, bad
	}
	root, duplicate := decodeChatObject(body)
	accounts, duplicateAccounts := decodeChatObject(root["accounts"])
	if duplicate || duplicateAccounts || accounts == nil || len(accounts) > riskAccountLimit || json.Unmarshal(root["version"], &doc.Version) != nil || doc.Version != riskStateVersion {
		return doc, nil, bad
	}
	if active, present := root["active"]; present {
		if len(root) != 3 || !bytes.Equal(bytes.TrimSpace(active), []byte("true")) {
			return doc, nil, bad
		}
		doc.Active = true
	} else if len(root) != 2 {
		return doc, nil, bad
	}
	doc.Accounts = make(map[string]riskAccount, len(accounts))
	for id, raw := range accounts {
		fields, duplicate := decodeChatObject(raw)
		var rec riskAccount
		if duplicate || len(fields) != 3 || !validRiskID(id) ||
			json.Unmarshal(fields["state"], &rec.State) != nil || rec.State != "restricted" ||
			json.Unmarshal(fields["reason"], &rec.Reason) != nil || rec.Reason != "account_restricted" ||
			json.Unmarshal(fields["recorded_at"], &rec.RecordedAt) != nil || rec.RecordedAt.IsZero() {
			return riskDocument{}, nil, bad
		}
		rec.RecordedAt = rec.RecordedAt.UTC()
		doc.Accounts[id] = rec
	}
	return doc, current, nil
}

func validRiskID(id string) bool {
	digest, ok := strings.CutPrefix(id, "workbuddy-")
	if !ok || len(digest) != 64 || strings.ToLower(digest) != digest {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func (r *riskState) integrityLocked() bool {
	if r.path == "" {
		return !r.bad
	}
	if r.file == nil || r.marker == "" {
		return false
	}
	file, err := os.Lstat(r.path)
	if err != nil || !os.SameFile(r.file, file) || !file.ModTime().Equal(r.file.ModTime()) || file.Size() != r.file.Size() || file.Mode() != r.file.Mode() {
		return false
	}
	marker, err := os.Lstat(r.marker)
	return err == nil && marker.Mode().IsRegular() && r.markerFile != nil && os.SameFile(r.markerFile, marker)
}

func riskUnavailable() *Error {
	return failure("risk_state_unavailable", "WorkBuddy risk state is unavailable; operator review is required", 503)
}

func (r *riskState) check(id string) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.bad || !r.integrityLocked() {
		r.bad = true
		return riskUnavailable()
	}
	if _, restricted := r.doc.Accounts[id]; restricted {
		return failure("account_restricted", "WorkBuddy restricted this account; account review is required", 403)
	}
	return nil
}

// restrict updates admission before acting on the durable result. Any failed
// persistence quarantines all credential use and retains the active marker.
func (r *riskState) restrict(id string, now time.Time) (changed bool, err error) {
	if r == nil {
		return false, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.doc.Accounts[id]; exists {
		return false, nil
	}
	if !validRiskID(id) || len(r.doc.Accounts) >= riskAccountLimit {
		r.bad = true
		return true, riskUnavailable()
	}
	r.doc.Accounts[id] = riskAccount{State: "restricted", Reason: "account_restricted", RecordedAt: now.UTC()}
	if r.bad || !r.integrityLocked() || r.path != "" && r.persistLocked() != nil {
		r.bad = true
		return true, riskUnavailable()
	}
	return true, nil
}

func (r *riskState) persistLocked() error {
	body, err := json.Marshal(r.doc)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(r.path), ".risk-state-*.tmp")
	if err != nil {
		return err
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }()
	_, writeErr := io.Copy(f, bytes.NewReader(body))
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(name, r.path); err != nil {
		return err
	}
	if err := syncRiskDirectory(r.path); err != nil {
		return err
	}
	r.file, err = os.Lstat(r.path)
	return err
}

func syncRiskDirectory(path string) error {
	// Windows does not expose directory fsync through os.File.Sync. Temp
	// contents are still synced; deployment requires a verified durable volume.
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func (r *riskState) close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.marker == "" || r.bad || !r.integrityLocked() {
		return
	}
	r.doc.Active = false
	if r.persistLocked() == nil && os.Remove(r.marker) == nil {
		_ = syncRiskDirectory(r.path)
	}
}
