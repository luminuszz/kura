package filter

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNew_PatternValidation(t *testing.T) {
	tests := []struct {
		name    string
		rules   Rules
		wantErr bool
	}{
		{
			name:    "empty rules",
			rules:   Rules{},
			wantErr: false,
		},
		{
			name: "valid include and exclude patterns",
			rules: Rules{
				IncludeFiles: []string{"**/*.go", "cmd/*.go"},
				ExcludeFiles: []string{"vendor/**", "*_test.go"},
			},
			wantErr: false,
		},
		{
			name: "invalid include pattern",
			rules: Rules{
				IncludeFiles: []string{"[unclosed"},
			},
			wantErr: true,
		},
		{
			name: "invalid exclude pattern",
			rules: Rules{
				ExcludeFiles: []string{"**/*.go", "[bad"},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New("", tc.rules)
			if (err != nil) != tc.wantErr {
				t.Fatalf("New() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestMatcher_IncludeAndExcludeFiles(t *testing.T) {
	m, err := New("", Rules{
		IncludeFiles: []string{"**/*.go", "README.md"},
		ExcludeFiles: []string{"vendor/**", "**/*_gen.go", "secret.go"},
	})
	if err != nil {
		t.Fatalf("New() unexpected error: %v", err)
	}

	tests := []struct {
		relPath string
		isDir   bool
		want    bool
	}{
		// Included files
		{"main.go", false, true},
		{"internal/app/server.go", false, true},
		{"README.md", false, true},
		// Leading ./ and / normalization
		{"./main.go", false, true},
		{"/internal/app/server.go", false, true},
		// Not in IncludeFiles
		{"notes.txt", false, false},
		{"internal/app/config.yaml", false, false},
		// Excluded files always win over IncludeFiles
		{"secret.go", false, false},
		{"internal/api_gen.go", false, false},
		{"vendor/pkg/lib.go", false, false},
		// Directories: allowed to descend unless excluded
		{"internal", true, true},
		{"internal/app", true, true},
		{"vendor", true, false},
		{"vendor/pkg", true, false},
	}

	for _, tc := range tests {
		got := m.Match(tc.relPath, tc.isDir)
		if got != tc.want {
			t.Errorf("Match(%q, isDir=%v) = %v, want %v", tc.relPath, tc.isDir, got, tc.want)
		}
	}
}

func TestMatcher_EmptyIncludeMatchesAllFiles(t *testing.T) {
	m, err := New("", Rules{
		ExcludeFiles: []string{"build/**"},
	})
	if err != nil {
		t.Fatalf("New() unexpected error: %v", err)
	}

	if !m.Match("anything.txt", false) {
		t.Error("expected anything.txt to match when IncludeFiles is empty")
	}
	if !m.Match("src/main.go", false) {
		t.Error("expected src/main.go to match when IncludeFiles is empty")
	}
	if m.Match("build", true) {
		t.Error("expected build dir to be excluded")
	}
	if m.Match("build/out.bin", false) {
		t.Error("expected build/out.bin to be excluded")
	}
}

func TestMatcher_ExcludeFileTypes(t *testing.T) {
	m, err := New("", Rules{
		ExcludeFileTypes: []string{".TMP", "log", ".Bak"},
	})
	if err != nil {
		t.Fatalf("New() unexpected error: %v", err)
	}

	tests := []struct {
		relPath string
		isDir   bool
		want    bool
	}{
		{"file.tmp", false, false},
		{"file.TMP", false, false},
		{"dir/app.log", false, false},
		{"dir/app.LOG", false, false},
		{"data.bak", false, false},
		{"file.txt", false, true},
		{"noext", false, true},
		// Directories are not excluded by ExcludeFileTypes
		{"cache.tmp", true, true},
	}

	for _, tc := range tests {
		got := m.Match(tc.relPath, tc.isDir)
		if got != tc.want {
			t.Errorf("Match(%q, isDir=%v) = %v, want %v", tc.relPath, tc.isDir, got, tc.want)
		}
	}
}

func TestMatcher_Gitignore(t *testing.T) {
	root := t.TempDir()
	gitignoreContent := `
# Comment line
   
*.log
build/
/dist
dir/sub
`
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(gitignoreContent), 0o600); err != nil {
		t.Fatalf("failed to write .gitignore: %v", err)
	}

	m, err := New(root, Rules{
		RespectGitignore: true,
	})
	if err != nil {
		t.Fatalf("New() unexpected error: %v", err)
	}

	tests := []struct {
		relPath string
		isDir   bool
		want    bool
	}{
		// *.log matches at root and nested
		{"app.log", false, false},
		{"logs/app.log", false, false},
		{"app.txt", false, true},
		// build/ matches directories anywhere and files inside them, not a file named build
		{"build", true, false},
		{"sub/build", true, false},
		{"build/output.bin", false, false},
		{"build", false, true},
		// /dist is anchored to root
		{"dist", true, false},
		{"dist", false, false},
		{"dist/bundle.js", false, false},
		{"packages/dist", true, true},
		{"packages/dist/bundle.js", false, true},
		// dir/sub contains slash -> anchored to root
		{"dir/sub", false, false},
		{"dir/sub", true, false},
		{"dir/sub/file.txt", false, false},
		{"other/dir/sub", false, true},
		// Regular files pass
		{"src/main.go", false, true},
		{"src", true, true},
	}

	for _, tc := range tests {
		got := m.Match(tc.relPath, tc.isDir)
		if got != tc.want {
			t.Errorf("Match(%q, isDir=%v) = %v, want %v", tc.relPath, tc.isDir, got, tc.want)
		}
	}
}

func TestMatcher_GitignoreMissingFile(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, Rules{
		RespectGitignore: true,
	})
	if err != nil {
		t.Fatalf("New() should not fail when .gitignore is missing, got: %v", err)
	}
	if !m.Match("app.log", false) {
		t.Error("expected app.log to match when .gitignore does not exist")
	}
}

func TestMatcher_Precedence(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("*.ignored\n"), 0o600); err != nil {
		t.Fatalf("failed to write .gitignore: %v", err)
	}

	m, err := New(root, Rules{
		IncludeFiles:     []string{"**/*"},
		ExcludeFiles:     []string{"explicit.go"},
		ExcludeFileTypes: []string{"tmp"},
		RespectGitignore: true,
	})
	if err != nil {
		t.Fatalf("New() unexpected error: %v", err)
	}

	if m.Match("explicit.go", false) {
		t.Error("ExcludeFiles should win over IncludeFiles")
	}
	if m.Match("scratch.tmp", false) {
		t.Error("ExcludeFileTypes should win over IncludeFiles")
	}
	if m.Match("secret.ignored", false) {
		t.Error("RespectGitignore should win over IncludeFiles")
	}
	if !m.Match("keep.go", false) {
		t.Error("keep.go should match")
	}
}
