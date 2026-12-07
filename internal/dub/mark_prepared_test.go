package dub

import (
	"context"
	"os"
	"testing"
)

func TestAccentMigrationKeepsReviewedAudioAndAllowsRerender(t *testing.T) {
	p, item, _ := reviewFixture(t)
	line := item.line
	state := p.Progress.Lines[line.ID]
	state.Reviewed = true
	p.Progress.Lines[line.ID] = state
	path := p.file(p.Paths.DubText, line.ID+".txt")
	marked := "Тек+ущий."
	migrated, err := p.storeAccents(line, path, "Текущий.", marked)
	if err != nil {
		t.Fatal(err)
	}
	// На диске ещё только намерение изменить текст, как при аварии до второй контрольной точки.
	restored, err := readProfile(p.root, "render")
	if err != nil {
		t.Fatal(err)
	}
	if err = restored.inspect(context.Background()); err != nil {
		t.Fatal(err)
	}
	recovered := restored.Progress.Lines[line.ID]
	if recovered != migrated || recovered.State != "ready" || !recovered.Reviewed || recovered.Audio != state.Audio || recovered.Words != state.Words || recovered.MaxSpeed != state.MaxSpeed || recovered.AccentText != accentSignature(marked) {
		t.Fatal(recovered, migrated)
	}
	if stable := p.inspectLine(line, recovered); stable != recovered {
		t.Fatal(stable)
	}
	if err := os.Remove(p.file(p.Paths.Translate, line.ID+".wav")); err != nil {
		t.Fatal(err)
	}
	pending := p.inspectLine(line, recovered)
	if pending.State != "pending_dub" || !pending.Adapted || pending.AccentText == "" {
		t.Fatal(pending)
	}
}

func TestInterruptedAccentMigrationWithOriginalOrEditedText(t *testing.T) {
	for _, tc := range []struct{ text, state string }{{"Текущий.", "ready"}, {"Чужая правка.", "pending_dub"}} {
		t.Run(tc.text, func(t *testing.T) {
			p, item, _ := reviewFixture(t)
			line := item.line
			path := p.file(p.Paths.DubText, line.ID+".txt")
			if _, err := p.storeAccents(line, path, "Текущий.", "Тек+ущий."); err != nil {
				t.Fatal(err)
			}
			if err := atomicWrite(path, []byte(tc.text+"\n")); err != nil {
				t.Fatal(err)
			}
			s := p.inspectLine(line, p.Progress.Lines[line.ID])
			if s.State != tc.state || s.AccentText != "" || s.PendingAccentInput != "" {
				t.Fatal(s)
			}
		})
	}
}

func TestAccentPairPreservesTargetInLongContext(t *testing.T) {
	a := ruAccent{vocab: map[string]int64{"[CLS]": 2, "[SEP]": 3, "<w>": 7, "</w>": 8}}
	left, right := make([]int64, 1024), make([]int64, 16)
	ids := a.pair(left, []int64{9}, right, []int64{10, 11})
	if len(ids) != 512 || ids[0] != 2 || ids[489] != 7 || ids[490] != 9 || ids[491] != 8 || ids[508] != 3 || ids[511] != 3 {
		t.Fatal(len(ids), ids[480:])
	}
}

func TestLegacyStressSignaturePreservesReadyTake(t *testing.T) {
	p, item, _ := reviewFixture(t)
	l := item.line
	old := p.Progress.Lines[l.ID]
	old.AccentText = signature(legacyAccentVersion, "Текущий.")
	current := p.inspectLine(l, old)
	if current.State != "ready" || current.Input != old.Input || current.Audio != old.Audio || current.AccentText != accentSignature("Текущий.") {
		t.Fatal(current)
	}
	if err := atomicWrite(p.file(p.Paths.DubText, l.ID+".txt"), []byte("Тек+ущий.")); err != nil {
		t.Fatal(err)
	}
	edited := p.inspectLine(l, old)
	if edited.State != "pending_dub" || edited.AccentText != "" {
		t.Fatal(edited)
	}
}
