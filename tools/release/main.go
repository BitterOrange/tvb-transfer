// Command release builds and packages the standalone relay for deployment.
package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"debug/pe"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type target struct{ os, arch string }
type releaseFile struct {
	name, diskPath string
	mode           int64
}

// releaseSource maps a project file to its archive name. The public template
// config.example.json ships as config.json; a local config.json is never read.
type releaseSource struct {
	source, name string
	mode         int64
}

// Linux archives also carry the systemd renewal templates used by
// issue-renew-cert.sh --mode schedule.
var linuxDeployFiles = []string{"deploy/systemd/tvb-transfer-renew.service", "deploy/systemd/tvb-transfer-renew.timer"}

func main() {
	goExecutable := flag.String("go", "go", "Go executable used for cross-compilation")
	root := flag.String("root", ".", "project directory")
	version := flag.String("version", "", "version to embed, such as 1.2.3; empty for a development build")
	flag.Parse()
	if *version != "" && !versionPattern.MatchString(*version) {
		fmt.Fprintln(os.Stderr, "release: -version must look like 1.2.3")
		os.Exit(1)
	}
	if err := build(*root, *goExecutable, *version); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

var versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,2})(\.(0|[1-9][0-9]{0,2})){2}$`)

func build(root, goExecutable, version string) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	required := append([]string{"go.mod", "config.example.json", "README.md", "CERTIFICATES.md", "THIRD_PARTY_NOTICES.txt", "LICENSE", "issue-renew-cert.ps1", "issue-renew-cert.sh"}, linuxDeployFiles...)
	for _, name := range required {
		if err := checkRegular(root, name); err != nil {
			return fmt.Errorf("required project file %s is missing or not a regular file", name)
		}
	}
	dist, err := outputDirectory(root, "dist")
	if err != nil {
		return err
	}
	notices, err := os.ReadFile(filepath.Join(root, "THIRD_PARTY_NOTICES.txt"))
	if err != nil {
		return err
	}
	linkerFlags := "-s -w"
	if version != "" {
		linkerFlags += " -X main.version=" + version
	}
	var checksumPaths []string
	for _, platform := range []target{{"windows", "amd64"}, {"linux", "amd64"}, {"linux", "arm64"}} {
		name := platform.os + "-" + platform.arch
		directory, err := outputDirectory(root, filepath.Join("dist", name))
		if err != nil {
			return err
		}
		binaryName := "tvb-transfer"
		if platform.os == "windows" {
			binaryName += ".exe"
		}
		binaryPath := filepath.Join(directory, binaryName)
		fmt.Printf("Building %s (CGO_ENABLED=0)...\n", name)
		command := exec.Command(goExecutable, "build", "-trimpath", "-ldflags="+linkerFlags, "-o", binaryPath, ".")
		command.Dir = root
		command.Env = buildEnvironment(os.Environ(), platform)
		command.Stdout, command.Stderr = os.Stdout, os.Stderr
		if err := command.Run(); err != nil {
			return fmt.Errorf("build %s: %w", name, err)
		}
		if err := validateBinary(binaryPath, platform); err != nil {
			return fmt.Errorf("validate %s: %w", name, err)
		}
		if err := checkNotices(binaryPath, strings.ReplaceAll(string(notices), "\r\n", "\n")); err != nil {
			return err
		}
		files, err := releaseFiles(root, directory, platform)
		if err != nil {
			return err
		}
		archiveName := "tvb-transfer-" + name
		if platform.os == "windows" {
			archiveName += ".zip"
			err = writeZip(filepath.Join(dist, archiveName), "tvb-transfer-"+name, files)
		} else {
			archiveName += ".tar.gz"
			err = writeTarGzip(filepath.Join(dist, archiveName), "tvb-transfer-"+name, files)
		}
		if err != nil {
			return fmt.Errorf("archive %s: %w", name, err)
		}
		checksumPaths = append(checksumPaths, filepath.ToSlash(filepath.Join(name, binaryName)), archiveName)
		fmt.Printf("Created %s\n", archiveName)
	}
	if err := writeChecksums(dist, checksumPaths); err != nil {
		return err
	}
	fmt.Printf("Release files and SHA256SUMS.txt are in %s\n", dist)
	fmt.Println("Linux ELF architecture and absence of a dynamic interpreter were checked; this packaging command does not execute Linux binaries.")
	return nil
}

func outputDirectory(root, relative string) (string, error) {
	directory := filepath.Join(root, relative)
	if !filepath.IsLocal(relative) {
		return "", fmt.Errorf("output path must remain inside the project")
	}
	if err := os.MkdirAll(directory, 0755); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return "", err
	}
	inside, err := filepath.Rel(root, resolved)
	if err != nil || !filepath.IsLocal(inside) || inside == "." {
		return "", fmt.Errorf("resolved output path is outside the project")
	}
	return resolved, nil
}

func buildEnvironment(original []string, platform target) []string {
	result := make([]string, 0, len(original)+3)
	for _, entry := range original {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(key, "GOOS") && !strings.EqualFold(key, "GOARCH") && !strings.EqualFold(key, "CGO_ENABLED") {
			result = append(result, entry)
		}
	}
	return append(result, "GOOS="+platform.os, "GOARCH="+platform.arch, "CGO_ENABLED=0")
}

// checkNotices requires a license notice for every module in the program.
// tools/notices regenerates the file.
func checkNotices(file, notices string) error {
	info, err := buildinfo.ReadFile(file)
	if err != nil {
		return err
	}
	for _, module := range info.Deps {
		if !strings.Contains(notices, "\n"+module.Path+" "+module.Version+"\n") {
			return fmt.Errorf("THIRD_PARTY_NOTICES.txt does not cover %s %s; run: go run ./tools/notices", module.Path, module.Version)
		}
	}
	return nil
}

func validateBinary(file string, platform target) error {
	if platform.os == "windows" {
		binary, err := pe.Open(file)
		if err != nil {
			return err
		}
		defer binary.Close()
		if binary.Machine != pe.IMAGE_FILE_MACHINE_AMD64 {
			return fmt.Errorf("unexpected PE architecture %x", binary.Machine)
		}
		return nil
	}
	binary, err := elf.Open(file)
	if err != nil {
		return err
	}
	defer binary.Close()
	want := elf.EM_X86_64
	if platform.arch == "arm64" {
		want = elf.EM_AARCH64
	}
	if binary.Machine != want || binary.Class != elf.ELFCLASS64 {
		return fmt.Errorf("unexpected ELF architecture %s/%s", binary.Machine, binary.Class)
	}
	for _, program := range binary.Progs {
		if program.Type == elf.PT_INTERP {
			return fmt.Errorf("Linux binary unexpectedly requires a dynamic interpreter")
		}
	}
	return nil
}

// Only these named files may enter a release. Never walk the source/output
// directory: deployments may keep users, certificates and DNS credentials there.
func releaseFiles(root, directory string, platform target) ([]releaseFile, error) {
	binaryName := "tvb-transfer"
	if platform.os == "windows" {
		binaryName += ".exe"
	} else if platform.os != "linux" {
		return nil, fmt.Errorf("unsupported release operating system")
	}
	sources := []releaseSource{{"config.example.json", "config.json", 0644}}
	for _, document := range []string{"README.md", "CERTIFICATES.md", "THIRD_PARTY_NOTICES.txt", "LICENSE"} {
		sources = append(sources, releaseSource{document, document, 0644})
	}
	if platform.os == "windows" {
		sources = append(sources, releaseSource{"issue-renew-cert.ps1", "issue-renew-cert.ps1", 0644})
		const firewall = "enable-public-access.ps1"
		if _, err := os.Lstat(filepath.Join(root, firewall)); err == nil {
			sources = append(sources, releaseSource{firewall, firewall, 0644})
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	} else {
		sources = append(sources, releaseSource{"issue-renew-cert.sh", "issue-renew-cert.sh", 0755})
		for _, unit := range linuxDeployFiles {
			sources = append(sources, releaseSource{unit, unit, 0644})
		}
	}
	files := []releaseFile{{binaryName, filepath.Join(directory, binaryName), 0755}}
	for _, entry := range sources {
		if err := checkRegular(root, entry.source); err != nil {
			return nil, fmt.Errorf("stage release file %s: %w", entry.source, err)
		}
		if err := makeParents(directory, entry.name); err != nil {
			return nil, fmt.Errorf("stage release file %s: %w", entry.name, err)
		}
		destination := filepath.Join(directory, filepath.FromSlash(entry.name))
		if err := copyFile(filepath.Join(root, filepath.FromSlash(entry.source)), destination, os.FileMode(entry.mode)); err != nil {
			return nil, fmt.Errorf("stage release file %s: %w", entry.source, err)
		}
		files = append(files, releaseFile{entry.name, destination, entry.mode})
	}
	return files, nil
}

// checkRegular requires every component of a slash-separated relative path to
// be a real directory/file inside root, so no symlink can redirect a release
// source to private deployment data.
func checkRegular(root, name string) error {
	if !filepath.IsLocal(filepath.FromSlash(name)) {
		return fmt.Errorf("release path must be relative and local")
	}
	parts := strings.Split(name, "/")
	current := root
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		last := i == len(parts)-1
		if (last && !info.Mode().IsRegular()) || (!last && !info.IsDir()) {
			return fmt.Errorf("release source must be a regular file, not a symlink")
		}
	}
	return nil
}

// makeParents creates the staging subdirectories for a nested archive entry,
// refusing to follow existing symlinks in the output tree.
func makeParents(directory, name string) error {
	parts := strings.Split(name, "/")
	current := directory
	for _, part := range parts[:len(parts)-1] {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			if err := os.Mkdir(current, 0755); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("release staging directory must be a real directory, not a symlink")
		}
	}
	return nil
}

func copyFile(source, destination string, mode os.FileMode) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("release source must be a regular file, not a symlink")
	}
	if existing, err := os.Lstat(destination); err == nil {
		if !existing.Mode().IsRegular() {
			return fmt.Errorf("release destination must be a regular file, not a symlink")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if err := os.WriteFile(destination, data, mode); err != nil {
		return err
	}
	return os.Chmod(destination, mode)
}

// entryName accepts a simple prefix and a relative name made of simple,
// slash-separated components (e.g. deploy/systemd/x.timer).
func entryName(prefix, name string) (string, error) {
	if !simpleComponent(prefix) || name == "" {
		return "", fmt.Errorf("archive entries must use simple relative names")
	}
	for _, part := range strings.Split(name, "/") {
		if !simpleComponent(part) {
			return "", fmt.Errorf("archive entries must use simple relative names")
		}
	}
	return path.Join(prefix, name), nil
}

func simpleComponent(part string) bool {
	return part != "" && part != "." && part != ".." && !strings.ContainsAny(part, "/\\:")
}

func writeZip(destination, prefix string, files []releaseFile) (err error) {
	file, err := os.Create(destination)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
	}()
	archive := zip.NewWriter(file)
	defer func() {
		if closeErr := archive.Close(); err == nil {
			err = closeErr
		}
	}()
	for _, entry := range files {
		name, err := entryName(prefix, entry.name)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(entry.diskPath)
		if err != nil {
			return err
		}
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(os.FileMode(entry.mode))
		header.Modified = time.Unix(0, 0).UTC()
		writer, err := archive.CreateHeader(header)
		if err != nil {
			return err
		}
		if _, err := writer.Write(data); err != nil {
			return err
		}
	}
	return nil
}

func writeTarGzip(destination, prefix string, files []releaseFile) (err error) {
	file, err := os.Create(destination)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
	}()
	compressed := gzip.NewWriter(file)
	defer func() {
		if closeErr := compressed.Close(); err == nil {
			err = closeErr
		}
	}()
	archive := tar.NewWriter(compressed)
	defer func() {
		if closeErr := archive.Close(); err == nil {
			err = closeErr
		}
	}()
	for _, entry := range files {
		name, err := entryName(prefix, entry.name)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(entry.diskPath)
		if err != nil {
			return err
		}
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: entry.mode, Size: int64(len(data)), Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0).UTC()}); err != nil {
			return err
		}
		if _, err := archive.Write(data); err != nil {
			return err
		}
	}
	return nil
}

func writeChecksums(directory string, names []string) error {
	sort.Strings(names)
	var output strings.Builder
	for _, name := range names {
		file, err := os.Open(filepath.Join(directory, filepath.FromSlash(name)))
		if err != nil {
			return err
		}
		digest := sha256.New()
		_, err = io.Copy(digest, file)
		closeErr := file.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		fmt.Fprintf(&output, "%x  %s\n", digest.Sum(nil), name)
	}
	return os.WriteFile(filepath.Join(directory, "SHA256SUMS.txt"), []byte(output.String()), 0644)
}
