package runlog

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// The value is put together here, so that no scanner takes it for a real key.
const keyShapedValue = "sk-" + "ant-api03-" + "NOT_A_KEY-0123456789"

func TestTheRedactorDropsKeyShapesAndTheRunsSecrets(t *testing.T) {
	r := NewRedactor("short", "access-token-value", "access-token-value-longer", "")
	got := r.Text("a access-token-value-longer b access-token-value c short " + keyShapedValue)
	if got != "a [redacted] b [redacted] c short [redacted]" {
		t.Fatalf("got %q", got)
	}
	if got := NewRedactor().Text("a " + keyShapedValue); got != "a [redacted]" {
		t.Fatalf("without secrets, got %q", got)
	}
}

// A private line that holds a key is dropped whole, not only its key, and so
// is the line escaped twice, as a tool's JSON output in a transcript holds it.
func TestTheRedactorDropsAPrivateLineWholeAndTwiceEscaped(t *testing.T) {
	notes := filepath.Join(t.TempDir(), "private.md")
	line := `The key ` + keyShapedValue + ` opens the "door" & <gate>`
	writeTestFile(t, notes, "# Private\n- "+line+"\n- short one\n")
	r := NewRedactor(PrivateLines(notes)...)
	for _, text := range []string{line, jsonText(line), jsonText(jsonText(line))} {
		if got := r.Text("a " + text + " b, short one"); got != "a [redacted] b, short one" {
			t.Fatalf("the private line was not dropped whole from %q: got %q", text, got)
		}
	}
}

func TestPrivateLinesComeFromPlainFilesOnly(t *testing.T) {
	folder := t.TempDir()
	notes, link := filepath.Join(folder, "private.md"), filepath.Join(folder, "link.md")
	writeTestFile(t, notes, "a private line that is long enough\n")
	if err := os.Symlink(notes, link); err != nil {
		t.Fatal(err)
	}
	if lines := PrivateLines(link, folder, filepath.Join(folder, "gone.md")); len(lines) != 0 {
		t.Fatalf("got %q", lines)
	}
	if lines := PrivateLines(link, notes); !slices.Contains(lines, "a private line that is long enough") {
		t.Fatalf("got %q", lines)
	}
}

func TestACopyOfATranscriptHoldsNoSecret(t *testing.T) {
	folder := t.TempDir()
	transcript := filepath.Join(folder, "transcript.jsonl")
	writeTestFile(t, transcript, "first access-token-value\n"+keyShapedValue+" and no line end")
	var out strings.Builder
	if err := NewRedactor("access-token-value").Copy(transcript, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "first [redacted]\n[redacted] and no line end" {
		t.Fatalf("got %q", got)
	}
}

// Whatever a run puts in its transcript's place is neither followed nor waited for.
func TestOnlyAPlainFileIsCopied(t *testing.T) {
	folder := t.TempDir()
	elsewhere, link, pipe := filepath.Join(folder, "elsewhere"), filepath.Join(folder, "link"), filepath.Join(folder, "pipe")
	writeTestFile(t, elsewhere, "not the run's\n")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{link, pipe, folder, filepath.Join(folder, "gone")} {
		var out strings.Builder
		if err := NewRedactor().Copy(source, &out); err == nil || out.Len() != 0 {
			t.Fatalf("%s: got %v and %q", filepath.Base(source), err, out.String())
		}
	}
}

func TestASignInsTokensAreSecrets(t *testing.T) {
	secrets := SignInSecrets([]byte(`{"OPENAI_API_KEY":null,"tokens":{"access_token":"one","refresh_token":"two","expires":3}}`))
	slices.Sort(secrets)
	if !slices.Equal(secrets, []string{"", "one", "two"}) {
		t.Fatalf("got %q", secrets)
	}
	if secrets := SignInSecrets([]byte("not a sign-in")); secrets != nil {
		t.Fatalf("got %q", secrets)
	}
}
