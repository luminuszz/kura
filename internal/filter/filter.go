package filter

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// Rules defines file and directory filtering criteria.
type Rules struct {
	IncludeFiles     []string
	ExcludeFiles     []string
	ExcludeFileTypes []string
	RespectGitignore bool
}

type gitignoreRule struct {
	pattern  string
	dirOnly  bool
	anchored bool
}

// Matcher evaluates relative paths against configured filter rules.
type Matcher struct {
	includeFiles     []string
	excludeFiles     []string
	excludeTypes     map[string]struct{}
	respectGitignore bool
	gitignore        []gitignoreRule
}

// New validates rules, normalizes extensions, and optionally loads root/.gitignore.
func New(root string, rules Rules) (*Matcher, error) {
	for _, pat := range rules.IncludeFiles {
		if !doublestar.ValidatePattern(pat) {
			return nil, fmt.Errorf("invalid include pattern %q", pat)
		}
	}
	for _, pat := range rules.ExcludeFiles {
		if !doublestar.ValidatePattern(pat) {
			return nil, fmt.Errorf("invalid exclude pattern %q", pat)
		}
	}

	excludeTypes := make(map[string]struct{}, len(rules.ExcludeFileTypes))
	for _, ext := range rules.ExcludeFileTypes {
		norm := strings.ToLower(strings.TrimPrefix(ext, "."))
		if norm != "" {
			excludeTypes[norm] = struct{}{}
		}
	}

	var gi []gitignoreRule
	if rules.RespectGitignore && root != "" {
		var err error
		gi, err = loadGitignore(filepath.Join(root, ".gitignore"))
		if err != nil {
			return nil, err
		}
	}

	return &Matcher{
		includeFiles:     append([]string(nil), rules.IncludeFiles...),
		excludeFiles:     append([]string(nil), rules.ExcludeFiles...),
		excludeTypes:     excludeTypes,
		respectGitignore: rules.RespectGitignore,
		gitignore:        gi,
	}, nil
}

// Match returns true if relPath should be included according to rule precedence.
func (m *Matcher) Match(relPath string, isDir bool) bool {
	p := filepath.ToSlash(relPath)
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimLeft(p, "/")

	// 1. ExcludeFiles always wins.
	for _, pat := range m.excludeFiles {
		if matchGlob(pat, p) {
			return false
		}
		if isDir {
			if matchGlob(pat, p+"/") {
				return false
			}
			if strings.HasSuffix(pat, "/**") && matchGlob(strings.TrimSuffix(pat, "/**"), p) {
				return false
			}
		}
	}

	// 2. ExcludeFileTypes applies to files only.
	if !isDir && len(m.excludeTypes) > 0 {
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(p), "."))
		if ext != "" {
			if _, excluded := m.excludeTypes[ext]; excluded {
				return false
			}
		}
	}

	// 3. .gitignore rules.
	if m.respectGitignore {
		for _, rule := range m.gitignore {
			if rule.matches(p, isDir) {
				return false
			}
		}
	}

	// 4. Directories not excluded above are traversed even when IncludeFiles is non-empty.
	if isDir {
		return true
	}

	// 5. Files: empty IncludeFiles matches everything; otherwise require at least one match.
	if len(m.includeFiles) == 0 {
		return true
	}
	for _, pat := range m.includeFiles {
		if matchGlob(pat, p) {
			return true
		}
	}
	return false
}

func (r gitignoreRule) matches(p string, isDir bool) bool {
	pat := r.pattern
	if !r.anchored {
		pat = "**/" + pat
	}

	if r.dirOnly {
		if isDir && matchGlob(pat, p) {
			return true
		}
		return matchGlob(pat+"/**/*", p)
	}

	return matchGlob(pat, p) || matchGlob(pat+"/**/*", p)
}

func matchGlob(pattern, name string) bool {
	matched, err := doublestar.Match(pattern, name)
	return err == nil && matched
}

func loadGitignore(path string) ([]gitignoreRule, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading .gitignore: %w", err)
	}
	defer f.Close()

	var rules []gitignoreRule
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		dirOnly := strings.HasSuffix(line, "/")
		line = strings.TrimSuffix(line, "/")

		leadingSlash := strings.HasPrefix(line, "/")
		line = strings.TrimPrefix(line, "/")
		if line == "" {
			continue
		}

		anchored := leadingSlash || strings.Contains(line, "/")
		rules = append(rules, gitignoreRule{
			pattern:  line,
			dirOnly:  dirOnly,
			anchored: anchored,
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scanning .gitignore: %w", err)
	}
	return rules, nil
}
