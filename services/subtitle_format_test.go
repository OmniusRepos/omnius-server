package services

import (
	"strings"
	"testing"
)

func TestSRTWithBOMConvertsToCleanVTT(t *testing.T) {
	// OpenSubtitles files often start with a UTF-8 BOM.
	srt := "\xEF\xBB\xBF1\r\n00:00:06,000 --> 00:00:12,074\r\nËshtë në rregull.\r\n\r\n2\r\n00:02:11,410 --> 00:02:13,090\r\nTelefonova AAA-në.\r\n"

	vtt := convertToVTT(toUTF8(srt))

	if !strings.HasPrefix(vtt, "WEBVTT\n\n1\r\n00:00:06.000 --> 00:00:12.074") {
		t.Fatalf("unexpected start: %q", vtt[:60])
	}
	if strings.Contains(vtt, "\xEF\xBB\xBF") {
		t.Error("BOM survived conversion")
	}
	if !strings.Contains(vtt, "Është në rregull.") || !strings.Contains(vtt, "00:02:11.410 --> 00:02:13.090") {
		t.Errorf("content damaged: %q", vtt)
	}
}

func TestToUTF8(t *testing.T) {
	if got := toUTF8("plain ë"); got != "plain ë" {
		t.Errorf("valid utf-8 changed: %q", got)
	}
	// Windows-1252 "ë" (0xEB) and "ç" (0xE7), as old Albanian subtitle files use.
	if got := toUTF8("nj\xEB \xE7ift"); got != "një çift" {
		t.Errorf("windows-1252 not converted: %q", got)
	}
	if got := toUTF8("\xEF\xBB\xBFnj\xEB"); got != "një" {
		t.Errorf("BOM + windows-1252: %q", got)
	}
}
