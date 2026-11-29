// Package ui prints ovsq's output. On a terminal it draws boxes and colour,
// the way Typer and Rich do. Anywhere else (a pipe, a file, a log, NO_COLOR
// set) it prints the same words as plain lines, so scripts can read them.
package ui

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/term"
)

// Printer writes ovsq's output to one stream.
type Printer struct {
	w      io.Writer
	styled bool
	r      *lipgloss.Renderer
	cols   int // the terminal's width, or 0 when unknown
}

// New returns a Printer for w, styled when w is a terminal and NO_COLOR is
// unset.
func New(w io.Writer) *Printer {
	p := &Printer{w: w, styled: IsTerminal(w) && os.Getenv("NO_COLOR") == "", r: lipgloss.NewRenderer(w)}
	if f, ok := w.(*os.File); ok && p.styled {
		if cols, _, err := term.GetSize(f.Fd()); err == nil {
			p.cols = cols
		}
	}
	return p
}

// Plain returns a Printer that never styles, for tests.
func Plain(w io.Writer) *Printer { return &Printer{w: w, r: lipgloss.NewRenderer(w)} }

// Styled reports whether the Printer draws boxes and colour.
func (p *Printer) Styled() bool { return p.styled }

// IsTerminal reports whether w is a terminal.
func IsTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

const (
	cyan   = lipgloss.Color("6")
	green  = lipgloss.Color("2")
	red    = lipgloss.Color("1")
	yellow = lipgloss.Color("3")
	grey   = lipgloss.Color("8")
)

func (p *Printer) style() lipgloss.Style { return p.r.NewStyle() }

// box draws a rounded panel with title set into its top border, as Rich
// does, at least width columns inside.
func (p *Printer) box(title string, colour lipgloss.Color, body string, minWidth ...int) string {
	b := lipgloss.RoundedBorder()
	st := p.style().Padding(0, 1)
	want := lipgloss.Width(body) + 2
	if len(minWidth) > 0 {
		want = max(want, minWidth[0]+2)
	}
	if p.cols > 0 {
		// Wrap the body rather than let the terminal break the border.
		want = min(want, p.cols-2)
	}
	st = st.Width(want)
	inner := st.Render(body)
	width := lipgloss.Width(inner)
	label := " " + title + " "
	fill := max(width-1-lipgloss.Width(label), 0)
	edge := p.style().Foreground(colour)
	top := edge.Render(b.TopLeft+b.Top) + p.style().Bold(true).Foreground(colour).Render(label) +
		edge.Render(strings.Repeat(b.Top, fill)+b.TopRight)
	rest := p.style().Border(b, false, true, true, true).BorderForeground(colour).Render(inner)
	return top + "\n" + rest
}

// Panel prints rows of label and value in a titled box, or as
// "label: value" lines when plain.
func (p *Printer) Panel(title string, rows [][2]string) {
	width := 0
	for _, r := range rows {
		width = max(width, len(r[0]))
	}
	var lines []string
	for _, r := range rows {
		if p.styled {
			lines = append(lines, p.style().Foreground(cyan).Render(fmt.Sprintf("%-*s", width, r[0]))+"  "+r[1])
		} else {
			lines = append(lines, fmt.Sprintf("%-*s %s", width+1, r[0]+":", r[1]))
		}
	}
	if !p.styled {
		fmt.Fprintln(p.w, strings.Join(lines, "\n"))
		return
	}
	fmt.Fprintln(p.w, p.box(title, cyan, strings.Join(lines, "\n")))
}

// Step prints one thing ovsq is doing.
func (p *Printer) Step(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if p.styled {
		msg = p.style().Foreground(grey).Render("• ") + msg
	}
	fmt.Fprintln(p.w, msg)
}

// Counter rewrites one line in place, for a running count. Call Done to end
// the line. Plain, it prints whole lines.
func (p *Printer) Counter(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if p.styled {
		fmt.Fprint(p.w, "\r"+p.style().Foreground(grey).Render("• ")+msg)
		return
	}
	fmt.Fprintln(p.w, msg)
}

// Done ends a Counter line.
func (p *Printer) Done() {
	if p.styled {
		fmt.Fprintln(p.w)
	}
}

// Live reports whether Counter rewrites its line.
func (p *Printer) Live() bool { return p.styled }

// Add prints a key that is (or would be) uploaded.
func (p *Printer) Add(verb, key string) { p.mark("+", green, verb, key) }

// Remove prints a key that is (or would be) deleted.
func (p *Printer) Remove(verb, key string) { p.mark("-", red, verb, key) }

func (p *Printer) mark(sign string, colour lipgloss.Color, verb, key string) {
	if p.styled {
		fmt.Fprintln(p.w, "  "+p.style().Foreground(colour).Bold(true).Render(sign)+" "+
			p.style().Foreground(grey).Render(verb)+" "+key)
		return
	}
	fmt.Fprintln(p.w, verb+" "+key)
}

// Warn prints something the user should look at that did not fail the run.
func (p *Printer) Warn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if p.styled {
		msg = p.style().Foreground(yellow).Render("! ") + msg
	}
	fmt.Fprintln(p.w, msg)
}

// Fail prints one failure inside a run, which carries on.
func (p *Printer) Fail(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if p.styled {
		fmt.Fprintln(p.w, "  "+p.style().Foreground(red).Bold(true).Render("✗")+" "+msg)
		return
	}
	fmt.Fprintln(p.w, "error: "+msg)
}

// Summary prints the closing counts: green when nothing failed, red when
// something did.
func (p *Printer) Summary(text string, failed bool) {
	if !p.styled {
		fmt.Fprintln(p.w, text)
		return
	}
	colour, sign := green, "✓"
	if failed {
		colour, sign = red, "✗"
	}
	fmt.Fprintln(p.w, p.style().Foreground(colour).Bold(true).Render(sign+" "+text))
}

// Error prints a fatal error and what to do about it: a red box titled
// Error, or "error: ..." and the hint as lines.
func (p *Printer) Error(err error, hint string) {
	if !p.styled {
		fmt.Fprintln(p.w, "error:", err)
		if hint != "" {
			fmt.Fprintln(p.w, hint)
		}
		return
	}
	body := err.Error()
	if hint != "" {
		body += "\n\n" + p.style().Foreground(yellow).Render("→ ") + strings.ReplaceAll(hint, "\n", "\n  ")
	}
	fmt.Fprintln(p.w, p.box("Error", red, body))
}

// Section is one box of help: rows of a name and what it does (names in
// colour), then free text.
type Section struct {
	Title string
	Rows  [][2]string
	Text  string
}

func (p *Printer) sectionBody(s Section) string {
	width := 0
	for _, r := range s.Rows {
		width = max(width, len(r[0]))
	}
	var lines []string
	for _, r := range s.Rows {
		name := fmt.Sprintf("%-*s", width, r[0])
		if p.styled {
			name = p.style().Foreground(cyan).Bold(true).Render(name)
		}
		desc := strings.ReplaceAll(r[1], "\n", "\n"+strings.Repeat(" ", width+2))
		lines = append(lines, name+"  "+desc)
	}
	if s.Text != "" {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, s.Text)
	}
	return strings.Join(lines, "\n")
}

// Help prints a usage line, an intro and sections, Typer style: every box
// as wide as the widest.
func (p *Printer) Help(usage, intro string, sections []Section) {
	if p.styled {
		fmt.Fprintln(p.w, p.style().Foreground(yellow).Bold(true).Render("Usage:")+" "+p.style().Bold(true).Render(usage))
	} else {
		fmt.Fprintln(p.w, "Usage: "+usage)
	}
	fmt.Fprintln(p.w)
	fmt.Fprintln(p.w, intro)
	bodies := make([]string, len(sections))
	width := 0
	for i, s := range sections {
		bodies[i] = p.sectionBody(s)
		width = max(width, lipgloss.Width(bodies[i]))
	}
	for i, s := range sections {
		fmt.Fprintln(p.w)
		if p.styled {
			fmt.Fprintln(p.w, p.box(s.Title, grey, bodies[i], width))
		} else {
			fmt.Fprintln(p.w, s.Title+":")
			fmt.Fprintln(p.w, "  "+strings.ReplaceAll(bodies[i], "\n", "\n  "))
		}
	}
}
