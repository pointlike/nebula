package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"

	"nebula/internal/lint"
)

func (c *checker) report(out io.Writer, format string) error {
	slices.SortFunc(c.diagnostics, func(a, b lint.Diagnostic) int {
		return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column),
			strings.Compare(a.Code, b.Code), strings.Compare(a.Message, b.Message))
	})
	// A top-level access can fail both lint and initialization. Prefer the
	// specific lint diagnostic with a hint at the same source position.
	c.diagnostics = slices.CompactFunc(c.diagnostics, func(a, b lint.Diagnostic) bool {
		if a.Code == "NB2001" {
			a, b = b, a
		}
		return a == b || a.Line > 0 && a.File == b.File && a.Line == b.Line && a.Column == b.Column &&
			a.Severity == "error" && strings.HasPrefix(a.Code, "NB1") && b.Code == "NB2001"
	})
	switch format {
	case "json":
		if err := json.NewEncoder(out).Encode(c.diagnostics); err != nil {
			return err
		}
	case "plain", "github":
		for _, d := range c.diagnostics {
			// The compiler and JSON use module-relative names. Editors and
			// Actions open paths relative to the invocation directory.
			if _, found := c.sources[d.File]; found || d.Line > 0 {
				d.File = filepath.Join(c.root, filepath.FromSlash(d.File))
			}
			if err := writeAnnotation(out, format, d); err != nil {
				return err
			}
		}
	default:
		c.printDiagnostics(out)
	}
	for _, d := range c.diagnostics {
		if d.Severity == "error" {
			return errors.New("check failed")
		}
	}
	return nil
}

// GitHub workflow commands escape message data and properties differently.
// Escape literal percent signs in the same pass, including pre-escaped input.
var (
	commandData     = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")
	commandProperty = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C")
	plainLine       = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")
)

func writeAnnotation(out io.Writer, format string, d lint.Diagnostic) error {
	message := d.Message
	if d.Hint != "" {
		message += " Hint: " + d.Hint
	}
	if format == "github" {
		where := "file=" + commandProperty.Replace(filepath.ToSlash(d.File))
		if d.Line > 0 {
			where += fmt.Sprintf(",line=%d,col=%d", d.Line, d.Column)
		}
		_, err := fmt.Fprintf(out, "::%s %s,title=%s::%s\n", d.Severity, where, d.Code, commandData.Replace(message))
		return err
	}
	where := plainLine.Replace(d.File)
	if d.Line > 0 {
		where += fmt.Sprintf(":%d:%d", d.Line, d.Column)
	}
	_, err := fmt.Fprintf(out, "%s: %s %s: %s\n", where, d.Severity, d.Code, plainLine.Replace(message))
	return err
}

func (c *checker) printDiagnostics(out io.Writer) {
	if len(c.diagnostics) == 0 {
		fmt.Fprintln(out, "No issues found.")
		return
	}
	var current string
	var lines []string
	for _, d := range c.diagnostics {
		where := d.File
		if d.Line > 0 {
			where += fmt.Sprintf(":%d:%d", d.Line, d.Column)
		}
		fmt.Fprintf(out, "%s  %s %s: %s\n", where, d.Severity, d.Code, d.Message)
		if current != d.File {
			current, lines = d.File, strings.Split(c.sources[d.File], "\n")
		}
		line := d.LineText
		if d.Line > 0 && d.Line <= len(lines) && lines[d.Line-1] != "" {
			line = lines[d.Line-1]
		}
		if line != "" && len(line) <= 4096 {
			printExcerpt(out, strings.TrimSuffix(line, "\r"), d.Line, d.Column)
		}
		if d.Hint != "" {
			fmt.Fprintln(out, "  "+d.Hint)
		}
	}
}

func printExcerpt(out io.Writer, line string, number, column int) {
	// Clip long options and command lines at rune boundaries, keeping the
	// same UTF-16 column convention as the source map.
	if len(line) > 160 && column > 0 {
		start, end, offset, units := 0, len(line), 0, 0
		for i, r := range line {
			if units < column-80 {
				start, offset = i, units
			}
			if units >= max(160, column+80) {
				end = i
				break
			}
			units += utf16.RuneLen(r)
		}
		clipped := line[start:end]
		if start > 0 {
			clipped, column = "…"+clipped, column-offset+1
		}
		if end < len(line) {
			clipped += "…"
		}
		line = clipped
	}
	units := utf16.Encode([]rune(line))
	fmt.Fprintf(out, "  %d │ %s\n", number, line)
	if column < 1 || column > len(units)+1 {
		return
	}
	padding := make([]byte, column-1)
	for i := range padding {
		padding[i] = ' '
		if units[i] == '\t' {
			padding[i] = '\t'
		}
	}
	fmt.Fprintf(out, "  %*s │ %s^\n", len(fmt.Sprint(number)), "", padding)
}
