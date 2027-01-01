package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

const devicesUsage = `Usage: tvb-transfer devices [-config config.json] <action>

Actions:
  invite [-ttl 24h] <account>          print a code that binds one TV to the account
  add [-replace] <account> <device id> bind a TV directly
  revoke <account>                     remove the TV and any open invitation
  list                                 show bound TVs and open invitations

Options:`

func runDevicesCLI(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("tvb-transfer devices", flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		fmt.Fprintln(out, devicesUsage)
		flags.PrintDefaults()
	}
	configPath := flags.String("config", "", "config file; defaults to config.json next to the program")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() == 0 {
		flags.Usage()
		return errors.New("devices: missing action")
	}
	action := flags.Arg(0)
	options := flag.NewFlagSet("tvb-transfer devices "+action, flag.ContinueOnError)
	options.SetOutput(out)
	var ttl time.Duration
	var replace bool
	want := 1
	switch action {
	case "invite":
		options.DurationVar(&ttl, "ttl", 24*time.Hour, "how long the code can be used, 1m to 720h")
	case "add":
		options.BoolVar(&replace, "replace", false, "replace the TV that the account already has")
		want = 2
	case "revoke":
	case "list":
		want = 0
	default:
		flags.Usage()
		return fmt.Errorf("devices: unknown action %q; use invite, add, revoke or list", action)
	}
	if err := options.Parse(flags.Args()[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if options.NArg() != want {
		flags.Usage()
		return fmt.Errorf("devices %s: wrong number of arguments; options go before the account", action)
	}
	if action == "invite" && (ttl < time.Minute || ttl > 720*time.Hour) {
		return errors.New("devices invite: -ttl must be between 1m and 720h")
	}
	var configArgs []string
	if *configPath != "" {
		configArgs = []string{"-config", *configPath}
	}
	cfg, _, _, err := parseConfig(configArgs)
	if err != nil {
		return err
	}
	path, now := cfg.auth.devicesFile, time.Now()
	if action == "list" {
		return listDevices(path, now, out)
	}
	account, device := options.Arg(0), options.Arg(1)
	if err := validateUsername(account); err != nil {
		return err
	}
	if err := checkFileOwner(cfg.baseDir); err != nil {
		return err
	}
	switch action {
	case "invite":
		var code, current string
		err := updateDeviceDatabase(path, now, true, func(database *deviceDatabase) error {
			code, current = database.invite(account, now.Add(ttl)), database.deviceOf(account)
			return nil
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Invitation code for %s: %s\nIt binds one TV and expires at %s. It is not shown again.\n",
			account, code, now.Add(ttl).Format("2006-01-02 15:04"))
		if current != "" {
			fmt.Fprintf(out, "Note: %s already has a TV (check code %s). Using this code for another TV replaces it.\n", account, displayCheckCode(current))
		}
	case "add":
		if !validDeviceID(device) {
			return errors.New("devices add: the device id must have the 43 characters shown on the binding page")
		}
		err := updateDeviceDatabase(path, now, true, func(database *deviceDatabase) error {
			return database.bind(account, device, replace, now)
		})
		if errors.Is(err, errAccountHasTV) {
			return fmt.Errorf("%w; use add -replace to replace it", err)
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "The TV is bound to %s. Its check code is %s; compare it with the TV.\n", account, displayCheckCode(device))
	case "revoke":
		err := updateDeviceDatabase(path, now, false, func(database *deviceDatabase) error {
			before := len(database.Accounts) + len(database.Invitations)
			database.remove(account)
			if len(database.Accounts)+len(database.Invitations) == before {
				return fmt.Errorf("%s has neither a TV nor an open invitation", account)
			}
			return nil
		})
		if err != nil {
			return noDevicesHint(err)
		}
		fmt.Fprintf(out, "%s: the TV and any open invitation were removed.\n", account)
	}
	return nil
}

func noDevicesHint(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("no TV has been set up yet; start with devices invite <account>")
	}
	return err
}

func listDevices(path string, now time.Time, out io.Writer) error {
	database, err := loadDeviceDatabase(path)
	if err != nil {
		return noDevicesHint(err)
	}
	for _, item := range database.Accounts {
		fmt.Fprintf(out, "%s\tcheck code %s\tdevice %s\tbound %s\n", item.Account, displayCheckCode(item.Device), item.Device, item.BoundAt.UTC().Format(time.RFC3339))
	}
	for _, item := range database.Invitations {
		if now.Before(item.Expires) {
			fmt.Fprintf(out, "%s\topen invitation\texpires %s\n", item.Account, item.Expires.UTC().Format(time.RFC3339))
		}
	}
	return nil
}
