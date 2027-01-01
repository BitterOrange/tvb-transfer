package main

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	devicesLockWait    = 2 * time.Second
	invitationAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"
	invitationLength   = 12
)

type deviceBinding struct {
	Account string    `json:"account"`
	Device  string    `json:"device"`
	BoundAt time.Time `json:"bound_at"`
}

type deviceInvitation struct {
	Account  string    `json:"account"`
	CodeHash string    `json:"code_hash"`
	Expires  time.Time `json:"expires"`
}

type deviceDatabase struct {
	Version     int                `json:"version"`
	Accounts    []deviceBinding    `json:"accounts"`
	Invitations []deviceInvitation `json:"invitations"`
}

var (
	errInvitation    = errors.New("the invitation is wrong, expired or used")
	errDeviceTaken   = errors.New("this TV is already bound to another account; revoke that account first")
	errAccountHasTV  = errors.New("the account already has another TV")
	deviceFileFields = []string{"version", "accounts", "invitations", "account", "device", "bound_at", "code_hash", "expires"}
)

// deviceBase64 has exactly one encoding for each value.
var deviceBase64 = base64.RawURLEncoding.Strict()

func validDeviceID(id string) bool {
	raw, err := deviceBase64.DecodeString(id)
	return err == nil && len(raw) == sha256.Size && len(id) == 43
}

// checkCode lets a person compare the TV with what a phone or the owner sees.
func checkCode(device string) string {
	sum := sha256.Sum256([]byte("tvb-transfer/check-code/v1\n" + device))
	return fmt.Sprintf("%06d", binary.BigEndian.Uint64(sum[:])%1000000)
}

func displayCheckCode(device string) string {
	code := checkCode(device)
	return code[:3] + " " + code[3:]
}

func (d *deviceDatabase) validate() error {
	if d.Version != 1 || d.Accounts == nil || d.Invitations == nil {
		return errors.New("device database requires version=1, an accounts array and an invitations array")
	}
	accounts, devices, invited := make(map[string]bool), make(map[string]bool), make(map[string]bool)
	for _, item := range d.Accounts {
		if err := validateUsername(item.Account); err != nil {
			return err
		}
		if !validDeviceID(item.Device) || item.BoundAt.IsZero() {
			return errors.New("device database contains an invalid TV")
		}
		if accounts[item.Account] || devices[item.Device] {
			return errors.New("device database contains a duplicate account or TV")
		}
		accounts[item.Account], devices[item.Device] = true, true
	}
	for _, item := range d.Invitations {
		if err := validateUsername(item.Account); err != nil {
			return err
		}
		if hash, err := hex.DecodeString(item.CodeHash); err != nil || len(hash) != sha256.Size || item.Expires.IsZero() {
			return errors.New("device database contains an invalid invitation")
		}
		if invited[item.Account] {
			return errors.New("device database contains two invitations for one account")
		}
		invited[item.Account] = true
	}
	return nil
}

// loadDeviceDatabase returns an os.ErrNotExist error only if there is no file.
// A symlink is refused, because an update would replace it.
func loadDeviceDatabase(path string) (deviceDatabase, error) {
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return deviceDatabase{}, errors.New("device database must be a regular file, not a symlink")
	}
	var database deviceDatabase
	err := readAccountJSON(path, "device database", deviceFileFields, &database)
	if err == nil {
		err = database.validate()
	}
	return database, err
}

// updateDeviceDatabase changes the file under a lock shared by the server and
// the CLI. An error from change leaves the file as it is.
func updateDeviceDatabase(path string, now time.Time, create bool, change func(*deviceDatabase) error) error {
	unlock, err := lockFile(path + ".lock")
	for deadline := time.Now().Add(devicesLockWait); errors.Is(err, errCertBusy); unlock, err = lockFile(path + ".lock") {
		if time.Now().After(deadline) {
			return errors.New("the device database is in use by another command; try again")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("lock device database: %w", err)
	}
	defer unlock()
	database, err := loadDeviceDatabase(path)
	if create && errors.Is(err, os.ErrNotExist) {
		database, err = deviceDatabase{Version: 1, Accounts: []deviceBinding{}, Invitations: []deviceInvitation{}}, nil
	}
	if err != nil {
		return err
	}
	database.Invitations = slices.DeleteFunc(database.Invitations, func(i deviceInvitation) bool { return !now.Before(i.Expires) })
	if err := change(&database); err != nil {
		return err
	}
	slices.SortFunc(database.Accounts, func(a, b deviceBinding) int { return cmp.Compare(a.Account, b.Account) })
	slices.SortFunc(database.Invitations, func(a, b deviceInvitation) int { return cmp.Compare(a.Account, b.Account) })
	if err := database.validate(); err != nil {
		return err
	}
	body, err := json.MarshalIndent(database, "", "  ")
	if err != nil {
		return err
	}
	if len(body) >= maxUserDatabaseBytes {
		return errors.New("updated device database exceeds 1 MiB")
	}
	if err := writeFileAtomic(path, append(body, '\n')); err != nil {
		return fmt.Errorf("replace device database: %w", err)
	}
	return nil
}

func (d *deviceDatabase) deviceOf(account string) string {
	for _, item := range d.Accounts {
		if item.Account == account {
			return item.Device
		}
	}
	return ""
}

func (d *deviceDatabase) bound(device string) bool {
	return slices.ContainsFunc(d.Accounts, func(item deviceBinding) bool { return item.Device == device })
}

// bind gives the account this TV and uses up its invitation.
func (d *deviceDatabase) bind(account, device string, replace bool, now time.Time) error {
	switch current := d.deviceOf(account); {
	case current == device:
	case d.bound(device):
		return errDeviceTaken
	case current != "" && !replace:
		return errAccountHasTV
	default:
		d.remove(account)
		d.Accounts = append(d.Accounts, deviceBinding{account, device, now.UTC().Truncate(time.Second)})
	}
	d.dropInvitation(account)
	return nil
}

// remove takes away the TV and the open invitation of the account.
func (d *deviceDatabase) remove(account string) {
	d.Accounts = slices.DeleteFunc(d.Accounts, func(item deviceBinding) bool { return item.Account == account })
	d.dropInvitation(account)
}

func (d *deviceDatabase) dropInvitation(account string) {
	d.Invitations = slices.DeleteFunc(d.Invitations, func(item deviceInvitation) bool { return item.Account == account })
}

// invite returns a new code; the file only gets its hash.
func (d *deviceDatabase) invite(account string, expires time.Time) string {
	code := make([]byte, 0, invitationLength)
	for random := make([]byte, 1); len(code) < invitationLength; {
		rand.Read(random)
		// Every character must be equally likely.
		if n := len(invitationAlphabet); int(random[0]) < 256/n*n {
			code = append(code, invitationAlphabet[int(random[0])%n])
		}
	}
	d.dropInvitation(account)
	d.Invitations = append(d.Invitations, deviceInvitation{account, invitationHash(string(code)), expires.UTC().Truncate(time.Second)})
	return string(code[:4]) + "-" + string(code[4:8]) + "-" + string(code[8:])
}

// redeem binds the TV to the account of an unexpired invitation.
func (d *deviceDatabase) redeem(code, device string, replace bool, now time.Time) (account string, err error) {
	hash := invitationHash(code)
	for _, item := range d.Invitations {
		if item.CodeHash == hash && now.Before(item.Expires) {
			return item.Account, d.bind(item.Account, device, replace, now)
		}
	}
	return "", errInvitation
}

var withoutSeparators = strings.NewReplacer(" ", "", "-", "")

func invitationHash(code string) string {
	sum := sha256.Sum256([]byte(strings.ToUpper(withoutSeparators.Replace(code))))
	return hex.EncodeToString(sum[:])
}
