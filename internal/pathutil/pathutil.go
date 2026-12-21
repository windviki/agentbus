package pathutil

import (
	"path/filepath"
	"runtime"
	"strings"
)

func Key(p string) string {
	p = filepath.Clean(strings.TrimSpace(p))
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	if runtime.GOOS == "darwin" {
		return normalizeDarwinPrefix(p)
	}
	return p
}

// normalizeDarwinPrefix canonicalizes macOS system symlinks (/tmp, /var, /etc
// -> /private/...) so hook paths like /tmp/repo compare equal to resolved
// paths from os.Getwd() or git rev-parse (/private/tmp/repo).
func normalizeDarwinPrefix(p string) string {
	for _, prefix := range []string{"/tmp", "/var", "/etc"} {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return "/private" + p
		}
	}
	return p
}

func Equal(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	return Key(a) == Key(b)
}

func Contains(a, b string) bool {
	if !Equal(a, b) {
		if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
			return false
		}
		a, b = Key(a), Key(b)
		sep := string(filepath.Separator)
		if strings.HasSuffix(b, sep) {
			return strings.HasPrefix(a, b)
		}
		return strings.HasPrefix(a, b+sep)
	}
	return true
}

func IsAbs(p string) bool {
	p = strings.TrimSpace(p)
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
		return true
	}
	if runtime.GOOS == "windows" && strings.HasPrefix(p, `\`) {
		return true
	}
	return len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) &&
		p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

func Rel(base, target string) (string, bool) {
	rel, err := filepath.Rel(base, target)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel), true
	}
	if runtime.GOOS == "darwin" {
		nb := normalizeDarwinPrefix(filepath.Clean(strings.TrimSpace(base)))
		nt := normalizeDarwinPrefix(filepath.Clean(strings.TrimSpace(target)))
		if nb != base || nt != target {
			rel, err = filepath.Rel(nb, nt)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return filepath.ToSlash(rel), true
			}
		}
	}
	return "", false
}

func ShortenHome(p, home string) string {
	if p == "" {
		return ""
	}
	if home != "" {
		if Equal(p, home) {
			return "~"
		}
		if rel, ok := Rel(home, p); ok && rel != "." {
			return "~/" + rel
		}
	}
	return filepath.ToSlash(p)
}
