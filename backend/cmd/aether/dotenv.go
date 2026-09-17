package main

import (
	"bufio"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// Loading .env, replacing python-dotenv.
//
// The file lives in the repo, but the frontend may launch the backend from
// anywhere, so the directory is found by walking up from the working directory
// rather than assumed. Variables already set in the environment win: the shell,
// or the Flutter parent, is a more deliberate choice than a file on disk.
//
// This has to run before anything reads a slot, which is why the model slots in
// package config are functions rather than variables — package-level variables
// are initialised before main gets to call this.

// maxWalk is how far up to look. Deep enough to find the repo root from a
// nested build directory, shallow enough not to wander into the home directory
// and read somebody else's .env.
const maxWalk = 6

func loadDotenv() {
	path := findDotenv()
	if path == "" {
		log.Print("[aether] no .env found — relying on the inherited environment")
		return
	}

	file, err := os.Open(path)
	if err != nil {
		log.Printf("[aether] could not read %s: %v", path, err)
		return
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		key, value, ok := parseLine(scanner.Text())
		if !ok {
			continue
		}
		// Never override. A token exported in the shell is what the user most
		// recently decided, and a stale file quietly winning over it is the kind
		// of bug that costs an afternoon.
		if _, present := os.LookupEnv(key); present {
			continue
		}
		os.Setenv(key, value)
	}
	if err := scanner.Err(); err != nil {
		log.Printf("[aether] error reading %s: %v", path, err)
		return
	}
	log.Printf("[aether] loaded environment from %s", path)
}

// findDotenv walks up from the working directory looking for a .env.
func findDotenv() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for i := 0; i < maxWalk; i++ {
		candidate := filepath.Join(dir, ".env")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// parseLine reads one KEY=VALUE line, reporting false for blanks and comments.
func parseLine(line string) (key, value string, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	// "export FOO=bar" is how these files are often written, and it is not a
	// variable called "export FOO".
	line = strings.TrimPrefix(line, "export ")

	key, value, found := strings.Cut(line, "=")
	if !found {
		return "", "", false
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", "", false
	}

	value = strings.TrimSpace(value)
	// Quotes are framing, not part of the value — a host written as
	// "http://localhost:11434/v1" would otherwise be dialled with the quotes
	// attached and fail to resolve.
	if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
		value = value[1 : len(value)-1]
	}
	return key, value, true
}
