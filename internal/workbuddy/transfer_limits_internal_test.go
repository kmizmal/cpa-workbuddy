package workbuddy

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestTransferFileRejectsOversizedTextAndRecordCount(t *testing.T) {
	if _, err := parseTransferFile(make([]byte, maxTransferText+1)); err == nil {
		t.Fatal("oversized transfer text was accepted")
	}
	records := make([]map[string]any, maxTransferRecords+1)
	for i := range records {
		records[i] = map[string]any{"access_token": "token", "uid": fmt.Sprintf("u%d", i), "domain": "www.workbuddy.ai"}
	}
	raw, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseTransferFile(raw); err == nil {
		t.Fatal("oversized record count was accepted")
	}
}

func TestTransferRecordFieldLimits(t *testing.T) {
	base := transferRecord{AccessToken: strings.Repeat("a", maxTransferTokenSize), UID: strings.Repeat("u", 16), Domain: "www.workbuddy.ai"}
	if problem := transferRecordProblem(base, 1); problem != "" {
		t.Fatalf("boundary record problem = %q", problem)
	}
	tooLargeToken := base
	tooLargeToken.AccessToken = strings.Repeat("a", maxTransferTokenSize+1)
	if problem := transferRecordProblem(tooLargeToken, 1); problem == "" {
		t.Fatal("oversized token was accepted")
	}
	tooLargeUID := base
	tooLargeUID.UID = strings.Repeat("u", maxTransferUID+1)
	if problem := transferRecordProblem(tooLargeUID, 1); problem == "" {
		t.Fatal("oversized uid was accepted")
	}
	tooLargeDomain := base
	tooLargeDomain.Domain = strings.Repeat("d", maxTransferDomain+1)
	if problem := transferRecordProblem(tooLargeDomain, 1); problem == "" {
		t.Fatal("oversized domain was accepted")
	}
}
