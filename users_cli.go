package main

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"

	"golang.org/x/term"
)

const usersUsage = "usage: tvb-transfer users [-config config.json] add|passwd|disable|enable <username>, or users [-config config.json] list"

// Configuration/CLI flag resolution belongs to the main command. Passwords
// are intentionally accepted only through a local terminal, never flags/env.
func runUserCommand(args []string, usersFile string, in *os.File, out io.Writer) error {
	read := func(prompt string) ([]byte, error) {
		if in == nil || !term.IsTerminal(int(in.Fd())) {
			return nil, errors.New("password entry requires an interactive terminal; run this command in your own Windows terminal or Linux shell")
		}
		fmt.Fprint(out, prompt)
		password, err := term.ReadPassword(int(in.Fd()))
		fmt.Fprintln(out)
		if err != nil {
			clear(password)
			return nil, errors.New("could not read password from terminal")
		}
		return password, nil
	}
	return runUserCommandWithReader(args, usersFile, out, read)
}

func runUserCommandWithReader(args []string, usersFile string, out io.Writer, read func(string) ([]byte, error)) error {
	if len(args) == 0 || usersFile == "" {
		return errors.New(usersUsage)
	}
	command := args[0]
	if command == "list" {
		if len(args) != 1 {
			return errors.New(usersUsage)
		}
		users, err := loadUserDatabase(usersFile)
		if err != nil {
			return err
		}
		var names []string
		for name := range users {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			status := "enabled"
			if users[name].Disabled {
				status = "disabled"
			}
			fmt.Fprintf(out, "%s\t%s\n", name, status)
		}
		return nil
	}
	if command != "add" && command != "passwd" && command != "disable" && command != "enable" {
		return errors.New(usersUsage)
	}
	if len(args) != 2 {
		return errors.New(usersUsage)
	}
	username := args[1]
	if err := validateUsername(username); err != nil {
		return err
	}
	users, err := loadUserDatabase(usersFile)
	if err != nil && !(command == "add" && errors.Is(err, os.ErrNotExist)) {
		return err
	}
	_, exists := users[username]
	if command == "add" && exists {
		return errors.New("username already exists; use users passwd to change its password")
	}
	if command != "add" && !exists {
		return errors.New("username does not exist")
	}
	var encoded string
	if command == "add" || command == "passwd" {
		password, err := read("Password (at least 12 characters): ")
		if err != nil {
			return err
		}
		defer clear(password)
		if err := validateNewPassword(password); err != nil {
			return err
		}
		confirm, err := read("Confirm password: ")
		if err != nil {
			return err
		}
		defer clear(confirm)
		if subtle.ConstantTimeCompare(password, confirm) != 1 {
			return errors.New("passwords do not match")
		}
		encoded, err = hashPassword(password)
		if err != nil {
			return err
		}
	}
	err = updateUserDatabase(usersFile, command == "add", func(current map[string]authUser) error {
		user, exists := current[username]
		if command == "add" {
			if exists {
				return errors.New("username was created by another command; no changes written")
			}
			current[username] = authUser{Username: username, PasswordHash: encoded}
			return nil
		}
		if !exists {
			return errors.New("username was removed by another command; no changes written")
		}
		switch command {
		case "passwd":
			user.PasswordHash = encoded
		case "disable":
			user.Disabled = true
		case "enable":
			user.Disabled = false
		}
		current[username] = user
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "User %s: %s completed.\n", username, command)
	return nil
}
