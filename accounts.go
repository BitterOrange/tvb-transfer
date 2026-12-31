package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"unicode/utf8"
)

const maxUserDatabaseBytes = 1 << 20

type authUser struct {
	Username     string `json:"username"`
	PasswordHash string `json:"password_hash"`
	Disabled     bool   `json:"disabled,omitempty"`
}

type userDatabase struct {
	Version int        `json:"version"`
	Users   []authUser `json:"users"`
}

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

func validateUsername(username string) error {
	if !usernamePattern.MatchString(username) {
		return errors.New("username must be 1-64 ASCII letters, digits, dots, underscores or hyphens")
	}
	return nil
}

func loadUserDatabase(path string) (map[string]authUser, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read user database: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("user database must be a regular file")
	}
	body, err := io.ReadAll(io.LimitReader(file, maxUserDatabaseBytes+1))
	if err != nil {
		return nil, errors.New("could not read user database")
	}
	if len(body) > maxUserDatabaseBytes {
		return nil, errors.New("user database exceeds 1 MiB")
	}
	body = bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf})
	if !utf8.Valid(body) {
		return nil, errors.New("user database must be valid UTF-8")
	}
	if err := uniqueAccountJSON(body); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var database userDatabase
	if err := decoder.Decode(&database); err != nil {
		return nil, fmt.Errorf("invalid user database JSON: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("user database must contain exactly one JSON object")
	}
	if database.Version != 1 || database.Users == nil {
		return nil, errors.New("user database requires version=1 and a users array")
	}
	users := make(map[string]authUser, len(database.Users))
	for _, user := range database.Users {
		if err := validateUsername(user.Username); err != nil {
			return nil, err
		}
		if _, exists := users[user.Username]; exists {
			return nil, errors.New("user database contains duplicate usernames")
		}
		if _, err := parsePasswordHash(user.PasswordHash); err != nil {
			return nil, fmt.Errorf("user database password hash: %w", err)
		}
		users[user.Username] = user
	}
	return users, nil
}

// encoding/json permits repeated object members. Reject ambiguous files and
// nulls before normal schema decoding; account configuration has no nulls.
func uniqueAccountJSON(body []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	var value func() error
	value = func() error {
		token, err := decoder.Token()
		if err != nil {
			return errors.New("invalid user database JSON")
		}
		if token == nil {
			return errors.New("user database fields cannot be null")
		}
		delimiter, compound := token.(json.Delim)
		if !compound {
			return nil
		}
		switch delimiter {
		case '{':
			keys := make(map[string]bool)
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return errors.New("invalid user database JSON")
				}
				name, ok := key.(string)
				if !ok || keys[name] {
					return errors.New("user database contains duplicate JSON fields")
				}
				switch name {
				case "version", "users", "username", "password_hash", "disabled":
				default:
					return errors.New("user database contains an unknown JSON field")
				}
				keys[name] = true
				if err := value(); err != nil {
					return err
				}
			}
			if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
				return errors.New("invalid user database JSON")
			}
		case '[':
			for decoder.More() {
				if err := value(); err != nil {
					return err
				}
			}
			if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
				return errors.New("invalid user database JSON")
			}
		default:
			return errors.New("invalid user database JSON")
		}
		return nil
	}
	if err := value(); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("user database must contain exactly one JSON object")
	}
	return nil
}

// The lock covers the entire read-modify-write transaction. Replacement uses a
// same-directory temporary file: failure never deletes or truncates the old DB.
func updateUserDatabase(path string, allowCreate bool, change func(map[string]authUser) error) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("create user database directory: %w", err)
	}
	lock, err := os.OpenFile(path+".lock", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("lock user database (another account command may be running): %w", err)
	}
	defer os.Remove(path + ".lock")
	defer lock.Close()
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("user database update requires a regular file, not a symlink")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	users, err := loadUserDatabase(path)
	if err != nil {
		if !allowCreate || !errors.Is(err, os.ErrNotExist) {
			return err
		}
		users = make(map[string]authUser)
	}
	if err := change(users); err != nil {
		return err
	}
	database := userDatabase{Version: 1, Users: make([]authUser, 0, len(users))}
	for name, user := range users {
		if name != user.Username {
			return errors.New("account update produced an inconsistent username")
		}
		if err := validateUsername(user.Username); err != nil {
			return err
		}
		if _, err := parsePasswordHash(user.PasswordHash); err != nil {
			return err
		}
		database.Users = append(database.Users, user)
	}
	sort.Slice(database.Users, func(i, j int) bool { return database.Users[i].Username < database.Users[j].Username })
	body, err := json.MarshalIndent(database, "", "  ")
	if err != nil {
		return errors.New("could not encode user database")
	}
	body = append(body, '\n')
	if len(body) > maxUserDatabaseBytes {
		return errors.New("updated user database exceeds 1 MiB")
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".users-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary user database: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(body); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := keepOwner(path, temporaryPath); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("replace user database: %w", err)
	}
	return nil
}
