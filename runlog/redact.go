// Package runlog saves what a run did: its transcripts without secrets, a report, and a short row
// with its models, tokens and time.
package runlog

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

// minPrivateLine is the smallest line of private notes that is taken out.
const minPrivateLine = 12

// PrivateLines are the lines of the files that hold an agent's private notes. A transcript holds
// what its run read and wrote, so give these lines to NewRedactor as secrets. Each comes as it is
// and as JSON writes it. Only the same words are caught: a run that put them otherwise is not. A
// file that isn't there, or isn't a plain file, has no lines.
func PrivateLines(files ...string) []string {
	var lines []string
	for _, file := range files {
		if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			for _, marker := range []string{"- ", "* ", "+ "} {
				line = strings.TrimPrefix(line, marker)
			}
			if utf8.RuneCountInString(line) < minPrivateLine {
				continue
			}
			// A tool's output is JSON inside a JSON transcript line, so the
			// words may be escaped twice.
			lines = append(lines, line, jsonText(line), jsonText(jsonText(line)))
		}
	}
	return lines
}

// jsonText is text as a JSON string holds it, without its quotes: what
// Claude Code and Codex write into their transcripts.
func jsonText(text string) string {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(text) != nil {
		return text
	}
	quoted := bytes.TrimSuffix(encoded.Bytes(), []byte("\n"))
	return string(quoted[1 : len(quoted)-1])
}

// Redactor drops what is shaped like an Anthropic sign-in or key, and every secret the run was
// given, such as a ChatGPT sign-in's tokens, wherever they appear.
type Redactor struct{ exact *strings.Replacer }

var anthropicSecret = regexp.MustCompile(`sk-ant-[a-z0-9]+-[A-Za-z0-9_-]+`)

const redacted = "[redacted]"

// NewRedactor drops these secrets too. One of fewer than 8 bytes is left alone, because it would
// match ordinary words.
func NewRedactor(secrets ...string) Redactor {
	var known []string
	for _, secret := range secrets {
		if len(secret) >= 8 && !slices.Contains(known, secret) {
			known = append(known, secret)
		}
	}
	if len(known) == 0 {
		return Redactor{}
	}
	// A longer secret goes first, so one inside another is never left in part.
	slices.SortStableFunc(known, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, 2*len(known))
	for _, secret := range known {
		pairs = append(pairs, secret, redacted)
	}
	return Redactor{exact: strings.NewReplacer(pairs...)}
}

// Text drops the exact secrets and private lines first, so a key inside one
// is never changed by the pattern before the whole is matched.
func (r Redactor) Text(text string) string {
	if r.exact != nil {
		text = r.exact.Replace(text)
	}
	return anthropicSecret.ReplaceAllString(text, redacted)
}

// Copy writes a redacted copy of the transcript at source to out. It never
// follows a link, nor waits on a FIFO, in the transcript's place.
func (r Redactor) Copy(source string, out io.Writer) (err error) {
	in, err := os.OpenFile(source, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	if info, err := in.Stat(); err != nil || !info.Mode().IsRegular() {
		return errors.Join(err, errors.New("the transcript is not a regular file"))
	}
	lines := bufio.NewReader(in)
	writer := bufio.NewWriter(out)
	for {
		line, readErr := lines.ReadString('\n')
		if _, err := writer.WriteString(r.Text(line)); err != nil {
			return err
		}
		if readErr == io.EOF {
			return writer.Flush()
		}
		if readErr != nil {
			return readErr
		}
	}
}

// SignInSecrets are the tokens of a ChatGPT sign-in, which Codex keeps in a
// file every command of the run can read.
func SignInSecrets(data []byte) []string {
	var auth struct {
		APIKey string         `json:"OPENAI_API_KEY"`
		Tokens map[string]any `json:"tokens"`
	}
	if json.Unmarshal(data, &auth) != nil {
		return nil
	}
	secrets := []string{auth.APIKey}
	for _, value := range auth.Tokens {
		if text, ok := value.(string); ok {
			secrets = append(secrets, text)
		}
	}
	return secrets
}
