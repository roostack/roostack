package pkgspec

import "testing"

func TestUpdateKind(t *testing.T) {
	for _, c := range []struct{ from, to, want string }{
		{"1.36.0-roostack.1", "1.36.0-roostack.2", UpdateRevision},
		{"1.36.0-roostack.1", "1.36.1-roostack.1", UpdatePatch},
		{"1.36.0-roostack.3", "1.37.0-roostack.1", UpdateMinor},
		{"1.9.4-roostack.1", "2.1.0-roostack.1", UpdateMajor},
		{"v1.2-roostack.1", "v1.2.1-roostack.1", UpdatePatch},
		{"15-roostack.1", "16-roostack.1", UpdateMajor},
		{"1.2.0-rc1-roostack.1", "1.2.0-roostack.1", UpdateOther},
		{"latest-roostack.1", "newer-roostack.1", UpdateOther},
		{"1.2.0-roostack.1", "1.1.9-roostack.1", UpdateOther},
		{"1.02.0-roostack.1", "1.3.0-roostack.1", UpdateMinor},
		{"1.02.0-roostack.1", "1.2.0-roostack.1", UpdateOther},
		{"26.09.2-roostack.1", "26.09.3-roostack.1", UpdatePatch}, // BookStack
		{"26.09.3-roostack.1", "26.12-roostack.1", UpdateMinor},
		{"1.43.5.11079-roostack.1", "1.43.6.11212-roostack.1", UpdatePatch}, // Plex
		{"1.43.5.11079-roostack.1", "1.43.5.11080-roostack.1", UpdatePatch},
		{"1.43.6.11212-roostack.1", "1.44.0.11300-roostack.1", UpdateMinor},
		{"1.43.6.11212-roostack.1", "1.43.5.11300-roostack.1", UpdateOther},
		{"1.2.3.4.5-roostack.1", "1.2.3.4.6-roostack.1", UpdateOther},
		{"1..2-roostack.1", "1.3-roostack.1", UpdateOther},
		{"1.+2-roostack.1", "1.3-roostack.1", UpdateOther},
		{"261029-roostack.1", "261223-roostack.1", UpdateMajor}, // PhotoPrism, before versioning: date
	} {
		if got := UpdateKind(c.from, c.to); got != c.want {
			t.Errorf("UpdateKind(%s, %s) = %s, want %s", c.from, c.to, got, c.want)
		}
	}
}

// With versioning: date, a new year isn't a major version.
func TestUpdateKindDates(t *testing.T) {
	p := &Package{Versioning: VersioningDate}
	for _, c := range []struct{ from, to, want string }{
		{"26.12.0-roostack.1", "27.1.0-roostack.1", UpdateMinor},
		{"26.11.2-roostack.1", "26.12.0-roostack.1", UpdateMinor},
		{"26.12.0-roostack.1", "26.12.1-roostack.1", UpdatePatch},
		{"2026.12.0-roostack.1", "2027.01.0-roostack.1", UpdateMinor}, // Pi-hole
		{"2027.01.0-roostack.1", "2027.01.1-roostack.1", UpdatePatch},
		{"v26.12-roostack.1", "v27.03-roostack.1", UpdateMinor},
		{"261029-roostack.1", "261223-roostack.1", UpdateMinor}, // PhotoPrism
		{"261223-roostack.1", "261223-roostack.2", UpdateRevision},
		{"27.1.0-roostack.1", "26.12.0-roostack.1", UpdateOther},
		// Not both dates, or not written the same way.
		{"0.31.0-roostack.1", "26.10.0-roostack.1", UpdateMajor}, // Memos
		{"0.11.0-roostack.1", "26.10.0-roostack.1", UpdateMajor},
		{"26.12.0-roostack.1", "2027.1.0-roostack.1", UpdateMajor},
		{"26.12.0-roostack.1", "27.13.0-roostack.1", UpdateMajor},
		{"261223-roostack.1", "20270101-roostack.1", UpdateMajor},
	} {
		if got := p.UpdateKind(c.from, c.to); got != c.want {
			t.Errorf("UpdateKind(%s, %s) = %s, want %s", c.from, c.to, got, c.want)
		}
	}
	if got := (&Package{}).UpdateKind("26.12.0", "27.1.0"); got != UpdateMajor {
		t.Errorf("without versioning: %s", got)
	}
}

func TestNotesSince(t *testing.T) {
	p := &Package{Version: "2.1.0-roostack.1", UpgradeNotes: []UpgradeNote{
		{Version: "2.1.0-roostack.1", Note: "c"},
		{Version: "1.9.0-roostack.1", Note: "a"},
		{Version: "2.0.0-roostack.1", Note: "b"},
	}}
	got := p.NotesSince("1.9.4-roostack.1")
	if len(got) != 2 || got[0].Note != "b" || got[1].Note != "c" {
		t.Errorf("NotesSince = %+v, want b then c", got)
	}
	if got := p.NotesSince("2.1.0-roostack.1"); len(got) != 0 {
		t.Errorf("no notes for the same version, got %+v", got)
	}
}
