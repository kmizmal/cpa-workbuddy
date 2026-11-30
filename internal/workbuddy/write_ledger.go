package workbuddy

import (
	"bytes"
	"crypto/sha256"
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
	writeLedgerVersion = 1
	writeLedgerLimit   = 1 << 20
	writeRecordLimit   = 4096
)

type writeRecord struct {
	Status    string    `json:"status"`
	UpdatedAt time.Time `json:"updated_at"`
}

type writeDocument struct {
	Version int                    `json:"version"`
	Records map[string]writeRecord `json:"records"`
}

type writeLedgerStamp struct {
	file   os.FileInfo
	digest [sha256.Size]byte
}

// writeLedger is a single-writer daily submission ledger. The service's risk
// state owns the persistent directory; isolated Go fixtures need no disk state.
type writeLedger struct {
	mu      sync.Mutex
	path    string
	bad     bool
	stamp   writeLedgerStamp
	records map[string]writeRecord
}

func newWriteLedger(configPath string) *writeLedger {
	l := &writeLedger{records: make(map[string]writeRecord)}
	if configPath == "" {
		return l
	}
	path, err := filepath.Abs(filepath.Join(filepath.Dir(configPath), "write-ledger.json"))
	if err != nil {
		l.bad = true
		return l
	}
	l.path = path
	// The same missing file can mean a new installation or lost submissions.
	// Require explicit deployment initialization; never bootstrap on a write path.
	if err := l.load(); err != nil {
		l.bad = true
	}
	return l
}

func readWriteLedger(path string) ([]byte, writeLedgerStamp, error) {
	bad := errors.New("invalid WorkBuddy write ledger")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > writeLedgerLimit || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, writeLedgerStamp{}, bad
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, writeLedgerStamp{}, err
	}
	current, statErr := f.Stat()
	body, readErr := io.ReadAll(io.LimitReader(f, writeLedgerLimit+1))
	closeErr := f.Close()
	if err := errors.Join(statErr, readErr, closeErr); err != nil {
		return nil, writeLedgerStamp{}, err
	}
	if len(body) > writeLedgerLimit || !os.SameFile(info, current) {
		return nil, writeLedgerStamp{}, bad
	}
	return body, writeLedgerStamp{file: current, digest: sha256.Sum256(body)}, nil
}

func (l *writeLedger) load() error {
	body, stamp, err := readWriteLedger(l.path)
	if err != nil {
		return err
	}
	bad := errors.New("invalid WorkBuddy write ledger")
	root, duplicate := decodeChatObject(body)
	var version int
	if duplicate || len(root) != 2 || json.Unmarshal(root["version"], &version) != nil || version != writeLedgerVersion {
		return bad
	}
	records, duplicateRecords := decodeChatObject(root["records"])
	if duplicateRecords || records == nil || len(records) > writeRecordLimit {
		return bad
	}
	for key, raw := range records {
		if !validWriteKey(key) {
			return bad
		}
		fields, duplicate := decodeChatObject(raw)
		var rec writeRecord
		if duplicate || len(fields) != 2 || json.Unmarshal(fields["status"], &rec.Status) != nil ||
			json.Unmarshal(fields["updated_at"], &rec.UpdatedAt) != nil || rec.UpdatedAt.IsZero() ||
			(rec.Status != "in_flight" && rec.Status != "confirmed" && rec.Status != "uncertain") {
			return bad
		}
		// A prior process may have died between sending and settling.
		if rec.Status == "in_flight" {
			rec.Status = "uncertain"
		}
		l.records[key] = rec
	}
	l.stamp = stamp
	return nil
}

func validWriteKey(key string) bool {
	parts := strings.Split(key, "|")
	if len(parts) != 3 || !validRiskID(parts[0]) {
		return false
	}
	if parts[1] != "checkin" && parts[1] != "daily_bonus" {
		return false
	}
	_, err := time.Parse(time.DateOnly, parts[2])
	return err == nil
}

func (l *writeLedger) integrityLocked() bool {
	if l.path == "" {
		return true
	}
	_, current, err := readWriteLedger(l.path)
	return err == nil && l.stamp.file != nil && os.SameFile(l.stamp.file, current.file) && current.digest == l.stamp.digest
}

func (l *writeLedger) begin(key string, now time.Time) (string, error) {
	if l == nil {
		return "", writeLedgerUnavailable()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.bad || !l.integrityLocked() || !validWriteKey(key) {
		l.bad = true
		return "", writeLedgerUnavailable()
	}
	if rec, ok := l.records[key]; ok {
		switch rec.Status {
		case "confirmed":
			return "confirmed", nil
		case "in_flight", "uncertain":
			return "pending", nil
		}
	}
	if len(l.records) >= writeRecordLimit {
		l.bad = true
		return "", writeLedgerUnavailable()
	}
	l.records[key] = writeRecord{Status: "in_flight", UpdatedAt: now.UTC()}
	if err := l.persistLocked(); err != nil {
		l.bad = true
		return "", writeLedgerUnavailable()
	}
	return "started", nil
}

func (l *writeLedger) settle(key, status string, now time.Time) error {
	if l == nil {
		return writeLedgerUnavailable()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.bad || !l.integrityLocked() || l.records[key].Status != "in_flight" {
		l.bad = true
		return writeLedgerUnavailable()
	}
	switch status {
	case "":
		delete(l.records, key)
	case "confirmed", "uncertain":
		l.records[key] = writeRecord{Status: status, UpdatedAt: now.UTC()}
	default:
		return errors.New("invalid write ledger status")
	}
	if err := l.persistLocked(); err != nil {
		l.bad = true
		return writeLedgerUnavailable()
	}
	return nil
}

func (l *writeLedger) persistLocked() error {
	if l.path == "" {
		return nil
	}
	body, err := json.Marshal(writeDocument{Version: writeLedgerVersion, Records: l.records})
	if err != nil {
		return err
	}
	if len(body) > writeLedgerLimit {
		return writeLedgerUnavailable()
	}
	f, err := os.CreateTemp(filepath.Dir(l.path), ".write-ledger-*.tmp")
	if err != nil {
		return err
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }()
	_, writeErr := io.Copy(f, bytes.NewReader(body))
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if !l.integrityLocked() {
		return writeLedgerUnavailable()
	}
	if err := os.Rename(name, l.path); err != nil {
		return err
	}
	if err := syncRiskDirectory(l.path); err != nil {
		return err
	}
	_, current, err := readWriteLedger(l.path)
	if err != nil || current.digest != sha256.Sum256(body) {
		return writeLedgerUnavailable()
	}
	l.stamp = current
	return nil
}

func writeLedgerUnavailable() *Error {
	return failure("write_ledger_unavailable", "WorkBuddy write ledger is unavailable; operator review is required", 503)
}

// CN uses UTC+8. For Global this date is a local safety index corroborated by
// the exact heatmap date before each write, not an upstream time-zone promise.
func dailyWriteDate(now time.Time) string {
	return now.In(beijingLocation).Format(time.DateOnly)
}

func writeLedgerKey(authID, action string, now time.Time) string {
	return authID + "|" + action + "|" + dailyWriteDate(now)
}
