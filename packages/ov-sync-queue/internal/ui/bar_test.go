package ui

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
)

func styledPrinter(buf *bytes.Buffer, cols int) *Printer {
	return &Printer{w: buf, styled: true, r: lipgloss.NewRenderer(buf), cols: cols}
}

func TestBarUnderConcurrentTicksAndLines(t *testing.T) {
	var buf bytes.Buffer
	p := styledPrinter(&buf, 80)
	p.StartBar("Uploading", 100)
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.Tick("docs/file.md")
			if i%10 == 0 {
				p.Step("a line above the bar")
			}
		}()
	}
	wg.Wait()
	if !p.Barred() {
		t.Fatal("the bar went away before EndBar")
	}
	p.EndBar()
	if p.Barred() {
		t.Fatal("the bar is still up after EndBar")
	}
	out := buf.String()
	if !strings.Contains(out, "100/100") || !strings.HasSuffix(out, "\n") {
		t.Fatalf("bar did not finish on its own line: %q", out[max(0, len(out)-80):])
	}
}

func TestBarCutsLongNamesByCharacter(t *testing.T) {
	var buf bytes.Buffer
	p := styledPrinter(&buf, 80)
	p.StartBar("Uploading", 1)
	p.Tick("notes/" + strings.Repeat("é", 60) + ".md")
	if !utf8.ValidString(buf.String()) {
		t.Fatal("the bar cut a character in half")
	}
	if !strings.Contains(buf.String(), "…") || !strings.Contains(buf.String(), ".md") {
		t.Fatal("a long name should keep its end behind …")
	}
}

func TestBarFitsANarrowTerminal(t *testing.T) {
	var buf bytes.Buffer
	p := styledPrinter(&buf, 40)
	p.StartBar("Checking", 1000)
	p.Tick("x")
	last := buf.String()[strings.LastIndex(buf.String(), "\r"):]
	if w := lipgloss.Width(strings.TrimPrefix(last, "\r\x1b[K")); w >= 40 {
		t.Fatalf("bar line is %d columns on a 40-column terminal", w)
	}
}

func TestBarNeverOverfills(t *testing.T) {
	var buf bytes.Buffer
	p := styledPrinter(&buf, 80)
	p.StartBar("Deleting", 1)
	p.Tick("a")
	p.Tick("b") // one more than total must not panic
	p.EndBar()
}

func TestPlainPrinterDrawsNoBar(t *testing.T) {
	var buf bytes.Buffer
	p := Plain(&buf)
	p.StartBar("Uploading", 3)
	p.Tick("a")
	p.EndBar()
	if buf.Len() != 0 || p.Barred() {
		t.Fatalf("plain printer drew %q", buf.String())
	}
}
