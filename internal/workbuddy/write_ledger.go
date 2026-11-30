package workbuddy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

// writeLedger records daily side-effecting submissions so an ambiguous result
// is never submitted again automatically. It is process-local state persisted
// next to the plugin config; a damaged file fails closed.
type writeLedger struct {
	mu      sync.Mutex
	path    string
	bad     bool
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
	if err := l.load(); err != nil {
		l.bad = true
	}
	return l
}

func (l *writeLedger) load() error {
	info, err := os.Lstat(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > writeLedgerLimit {
		return errors.New("invalid WorkBuddy write ledger")
	}
	body, err := os.ReadFile(l.path)
	if err != nil || len(body) > writeLedgerLimit {
		return errors.New("invalid WorkBuddy write ledger")
	}
	root, duplicate := decodeChatObject(body)
	var version int
	if duplicate || len(root) != 2 || json.Unmarshal(root["version"], &version) != nil || version != writeLedgerVersion {
		return errors.New("invalid WorkBuddy write ledger")
	}
	records, duplicateRecords := decodeChatObject(root["records"])
	if duplicateRecords || records == nil || len(records) > writeRecordLimit {
		return errors.New("invalid WorkBuddy write ledger")
	}
	for key, raw := range records {
		if !validWriteKey(key) {
			return errors.New("invalid WorkBuddy write ledger")
		}
		fields, duplicate := decodeChatObject(raw)
		var rec writeRecord
		if duplicate || len(fields) != 2 || json.Unmarshal(fields["status"], &rec.Status) != nil ||
			json.Unmarshal(fields["updated_at"], &rec.UpdatedAt) != nil || rec.UpdatedAt.IsZero() ||
			(rec.Status != "in_flight" && rec.Status != "confirmed" && rec.Status != "uncertain") {
			return errors.New("invalid WorkBuddy write ledger")
		}
		// A process that died while a submission was in flight cannot know
		// whether the upstream applied it. Treat it as uncertain on load.
		if rec.Status == "in_flight" {
			rec.Status = "uncertain"
		}
		l.records[key] = rec
	}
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
	_, err := time.Parse("2006-01-02", parts[2])
	return err == nil
}

func (l *writeLedger) begin(key string, now time.Time) (string, error) {
	if l == nil {
		return "", nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.bad || !validWriteKey(key) {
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
		delete(l.records, key)
		l.bad = true
		return "", writeLedgerUnavailable()
	}
	return "started", nil
}

func (l *writeLedger) settle(key, status string, now time.Time) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.bad {
		return writeLedgerUnavailable()
	}
	switch status {
	case "":
		delete(l.records, key)
	case "confirmed", "uncertain":
		l.records[key] = writeRecord{Status: status, UpdatedAt: now.UTC()}
	default:
		return fmt.Errorf("invalid write ledger status")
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
	if err := os.Rename(name, l.path); err != nil {
		return err
	}
	return syncRiskDirectory(l.path)
}

func writeLedgerUnavailable() *Error {
	return failure("write_ledger_unavailable", "WorkBuddy write ledger is unavailable; operator review is required", 503)
}

func writeLedgerKey(authID, action string, now time.Time) string {
	return authID + "|" + action + "|" + now.In(beijingLocation).Format(time.DateOnly)
}
