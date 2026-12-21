package tui

import (
	"fmt"
	"strings"
)

// SplitArgs splits a command line into shell-style tokens supporting single quotes,
// double quotes, and backslash escapes.
func SplitArgs(input string) ([]string, error) {
	var (
		args     []string
		buf      strings.Builder
		inToken  bool
		inSingle bool
		inDouble bool
		escaped  bool
	)
	for _, r := range input {
		if escaped {
			buf.WriteRune(r)
			escaped = false
			inToken = true
			continue
		}
		if r == '\\' && !inSingle {
			escaped = true
			inToken = true
			continue
		}
		if r == '\'' && !inDouble {
			inSingle = !inSingle
			inToken = true
			continue
		}
		if r == '"' && !inSingle {
			inDouble = !inDouble
			inToken = true
			continue
		}
		if (r == ' ' || r == '\t' || r == '\n') && !inSingle && !inDouble {
			if inToken {
				args = append(args, buf.String())
				buf.Reset()
				inToken = false
			}
			continue
		}
		buf.WriteRune(r)
		inToken = true
	}
	if escaped {
		return nil, fmt.Errorf("trailing escape character")
	}
	if inSingle || inDouble {
		return nil, fmt.Errorf("unclosed quote in command")
	}
	if inToken {
		args = append(args, buf.String())
	}
	return args, nil
}

// NormalizeCLIArgs strips an optional leading "hbots" (or legacy "botgate") token
// and ensures the command runs under "demo" so users can type `server init`,
// `demo server init`, or paste full commands (`hbots demo server init`) seamlessly.
func NormalizeCLIArgs(args []string) []string {
	if len(args) > 0 && (args[0] == "hbots" || args[0] == "botgate") {
		args = args[1:]
	}
	if len(args) == 0 {
		return nil
	}
	if args[0] != "demo" {
		out := make([]string, 0, len(args)+1)
		out = append(out, "demo")
		out = append(out, args...)
		return out
	}
	return args
}

// ActiveToken describes the token at the cursor for autocomplete replacement.
type ActiveToken struct {
	Completed    []string
	Current      string
	ReplaceStart int // rune index in input where Current begins
	ReplaceEnd   int // rune index in input (cursor position)
}

// TokenContext parses input up to cursor (rune index) into completed tokens before
// the active token plus the partial token currently being typed.
func TokenContext(input string, cursor int) ActiveToken {
	runes := []rune(input)
	if cursor < 0 {
		cursor = 0
	}
	if cursor > len(runes) {
		cursor = len(runes)
	}
	prefix := runes[:cursor]

	var (
		completed  []string
		buf        strings.Builder
		inToken    bool
		inSingle   bool
		inDouble   bool
		escaped    bool
		tokenStart = cursor
	)
	for i, r := range prefix {
		if escaped {
			buf.WriteRune(r)
			escaped = false
			if !inToken {
				tokenStart = i
				inToken = true
			}
			continue
		}
		if r == '\\' && !inSingle {
			escaped = true
			if !inToken {
				tokenStart = i
				inToken = true
			}
			continue
		}
		if r == '\'' && !inDouble {
			inSingle = !inSingle
			if !inToken {
				tokenStart = i
				inToken = true
			}
			continue
		}
		if r == '"' && !inSingle {
			inDouble = !inDouble
			if !inToken {
				tokenStart = i
				inToken = true
			}
			continue
		}
		if (r == ' ' || r == '\t') && !inSingle && !inDouble {
			if inToken {
				completed = append(completed, buf.String())
				buf.Reset()
				inToken = false
			}
			tokenStart = i + 1
			continue
		}
		if !inToken {
			tokenStart = i
			inToken = true
		}
		buf.WriteRune(r)
	}

	current := ""
	if inToken {
		current = buf.String()
	} else {
		tokenStart = cursor
	}

	return ActiveToken{
		Completed:    completed,
		Current:      current,
		ReplaceStart: tokenStart,
		ReplaceEnd:   cursor,
	}
}
