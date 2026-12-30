package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestArchivesPreserveExecutableModeAndOnlyIncludeAllowlistedFiles(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "binary")
	config := filepath.Join(dir, "config.json")
	certificateScript := filepath.Join(dir, "issue-renew-cert.sh")
	for file, body := range map[string]string{binary: "ELF fixture", config: "{}", certificateScript: "#!/bin/sh\nexit 0\n", filepath.Join(dir, "secret.log"): "must not be packaged"} {
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files := []releaseFile{{"tvb-transfer", binary, 0755}, {"config.json", config, 0644}, {"issue-renew-cert.sh", certificateScript, 0755},
		{"deploy/systemd/tvb-transfer-renew.timer", config, 0644}}
	tarPath := filepath.Join(dir, "linux.tar.gz")
	if err := writeTarGzip(tarPath, "tvb-transfer-linux-amd64", files); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer compressed.Close()
	archive := tar.NewReader(compressed)
	for _, expected := range files {
		header, err := archive.Next()
		if err != nil {
			t.Fatal(err)
		}
		if header.Name != "tvb-transfer-linux-amd64/"+expected.name || header.Mode != expected.mode || header.Typeflag != tar.TypeReg {
			t.Fatalf("bad archive header: %+v", header)
		}
		body, err := io.ReadAll(archive)
		if err != nil || int64(len(body)) != header.Size {
			t.Fatalf("bad archive body: %v", err)
		}
	}
	if _, err := archive.Next(); err != io.EOF {
		t.Fatalf("unexpected extra archive entry: %v", err)
	}
	zipPath := filepath.Join(dir, "windows.zip")
	if err := writeZip(zipPath, "tvb-transfer-windows-amd64", files); err != nil {
		t.Fatal(err)
	}
	zipArchive, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zipArchive.Close()
	if len(zipArchive.File) != len(files) {
		t.Fatal("unexpected ZIP entry count")
	}
	for i, entry := range zipArchive.File {
		if entry.Name != "tvb-transfer-windows-amd64/"+files[i].name || entry.Mode().Perm() != os.FileMode(files[i].mode) {
			t.Fatalf("unexpected ZIP entry name or mode: %s %v", entry.Name, entry.Mode())
		}
	}
}

func releaseTestProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	public := append([]string{"config.example.json", "README.md", "CERTIFICATES.md", "THIRD_PARTY_NOTICES.txt", "LICENSE", "issue-renew-cert.ps1", "issue-renew-cert.sh", "enable-public-access.ps1"}, linuxDeployFiles...)
	for _, name := range public {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("public fixture: "+name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// A real deployment keeps its own config.json (with the real domain) next to the template.
	for _, name := range []string{"config.json", "users.json", ".users.json", ".users.json.lock", "privkey.pem", ".secrets/dns-token", ".acme/account.json",
		"certs/privkey.pem", "certs/fullchain.pem", ".certs/privkey.pem", ".certs/fullchain.pem", "deploy/systemd/private.env"} {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("private deployment fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestReleaseFilesExcludeDeploymentSecretsAndSelectPlatformScript(t *testing.T) {
	for _, platform := range []target{{"windows", "amd64"}, {"linux", "amd64"}, {"linux", "arm64"}} {
		t.Run(platform.os+"-"+platform.arch, func(t *testing.T) {
			root, directory := releaseTestProject(t), t.TempDir()
			// Existing output-directory secrets must not become archive entries.
			if err := os.WriteFile(filepath.Join(directory, "users.json"), []byte("private output fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			want := map[string]int64{"config.json": 0644, "README.md": 0644, "CERTIFICATES.md": 0644, "THIRD_PARTY_NOTICES.txt": 0644, "LICENSE": 0644}
			if platform.os == "windows" {
				want["tvb-transfer.exe"], want["issue-renew-cert.ps1"], want["enable-public-access.ps1"] = 0755, 0644, 0644
			} else {
				want["tvb-transfer"], want["issue-renew-cert.sh"] = 0755, 0755
				for _, unit := range linuxDeployFiles {
					want[unit] = 0644
				}
				// An existing script also needs its permissions corrected.
				if err := os.WriteFile(filepath.Join(directory, "issue-renew-cert.sh"), []byte("old script"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			files, err := releaseFiles(root, directory, platform)
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != len(want) {
				t.Fatalf("release file count=%d; want %d", len(files), len(want))
			}
			for _, entry := range files {
				mode, exists := want[entry.name]
				if !exists || entry.mode != mode || entry.diskPath != filepath.Join(directory, filepath.FromSlash(entry.name)) {
					t.Fatalf("unexpected release entry: %+v", entry)
				}
				delete(want, entry.name)
				if strings.HasPrefix(entry.name, "tvb-transfer") {
					continue // Building the executable is outside this packaging test.
				}
				source := entry.name
				if source == "config.json" {
					source = "config.example.json" // The local config.json must never be packaged.
				}
				body, err := os.ReadFile(entry.diskPath)
				if err != nil || string(body) != "public fixture: "+source {
					t.Fatalf("wrong staged file %s: %v", entry.name, err)
				}
				if runtime.GOOS != "windows" {
					info, err := os.Stat(entry.diskPath)
					if err != nil || info.Mode().Perm() != os.FileMode(mode) {
						t.Fatalf("staged mode incorrect for %s: %v", entry.name, err)
					}
				}
			}
			if len(want) != 0 {
				t.Fatalf("missing required release files: %v", want)
			}
			private, err := os.ReadFile(filepath.Join(directory, "users.json"))
			if err != nil || string(private) != "private output fixture" {
				t.Fatal("packaging modified an existing user database")
			}
		})
	}
}

func TestReleaseFilesRequireCertificateDocumentsAndScripts(t *testing.T) {
	for _, missing := range []string{"config.example.json", "CERTIFICATES.md", "THIRD_PARTY_NOTICES.txt", "LICENSE", "issue-renew-cert.sh", "deploy/systemd/tvb-transfer-renew.timer"} {
		t.Run(missing, func(t *testing.T) {
			root := releaseTestProject(t)
			if err := os.Remove(filepath.Join(root, filepath.FromSlash(missing))); err != nil {
				t.Fatal(err)
			}
			if _, err := releaseFiles(root, t.TempDir(), target{"linux", "amd64"}); err == nil {
				t.Fatal("incomplete release was accepted")
			}
		})
	}
	root := releaseTestProject(t)
	if err := os.Remove(filepath.Join(root, "enable-public-access.ps1")); err != nil {
		t.Fatal(err)
	}
	files, err := releaseFiles(root, t.TempDir(), target{"windows", "amd64"})
	if err != nil || len(files) != 7 {
		t.Fatalf("optional firewall script unexpectedly required: %v", err)
	}
}

func TestReleaseCopyRejectsSymlinksToSecrets(t *testing.T) {
	root, directory := releaseTestProject(t), t.TempDir()
	source := filepath.Join(root, "CERTIFICATES.md")
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "privkey.pem")
	if err := os.Symlink(secret, source); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	if _, err := releaseFiles(root, directory, target{"linux", "amd64"}); err == nil {
		t.Fatal("release followed a source symlink into a private file")
	}
	destination := filepath.Join(directory, "README.md")
	if err := os.Remove(destination); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, destination); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(filepath.Join(root, "README.md"), destination, 0644); err == nil {
		t.Fatal("release followed an output symlink and overwrote a private file")
	}
	body, err := os.ReadFile(secret)
	if err != nil || string(body) != "private deployment fixture" {
		t.Fatal("private file changed during rejected staging")
	}
}

func TestArchiveNamesRejectTraversalAndAbsolutePaths(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "../secret", "/secret", `C:\secret`, "C:secret", `nested\secret`, "deploy//x", "deploy/../x", "deploy/./x", "deploy/"} {
		if _, err := entryName("release", bad); err == nil {
			t.Errorf("accepted entry name %q", bad)
		}
		if _, err := entryName(bad, "binary"); err == nil {
			t.Errorf("accepted prefix %q", bad)
		}
	}
	if got, err := entryName("release", "deploy/systemd/tvb-transfer-renew.timer"); err != nil || got != "release/deploy/systemd/tvb-transfer-renew.timer" {
		t.Fatalf("nested entry=%q, %v", got, err)
	}
}

func TestBuildEnvironmentReplacesCrossCompilationVariables(t *testing.T) {
	got := buildEnvironment([]string{"PATH=keep", "GOOS=windows", "goarch=386", "CGO_ENABLED=1"}, target{"linux", "arm64"})
	want := "PATH=keep|GOOS=linux|GOARCH=arm64|CGO_ENABLED=0"
	if strings.Join(got, "|") != want {
		t.Fatalf("environment=%v", got)
	}
}

func TestReleaseFilesRejectSymlinkedDeployDirectory(t *testing.T) {
	root := releaseTestProject(t)
	deploy := filepath.Join(root, "deploy")
	if err := os.RemoveAll(deploy); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, ".secrets")
	if err := os.MkdirAll(filepath.Join(private, "systemd"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, deploy); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	for _, unit := range linuxDeployFiles {
		name := filepath.Join(root, filepath.FromSlash(unit))
		if err := os.WriteFile(name, []byte("private deployment fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := releaseFiles(root, t.TempDir(), target{"linux", "amd64"}); err == nil {
		t.Fatal("release followed a symlinked deploy directory")
	}
}

func TestReleaseFilesNeverReadLocalConfig(t *testing.T) {
	root, directory := releaseTestProject(t), t.TempDir()
	if err := os.Remove(filepath.Join(root, "config.json")); err != nil {
		t.Fatal(err)
	}
	files, err := releaseFiles(root, directory, target{"windows", "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range files {
		if entry.name == "config.json" {
			body, err := os.ReadFile(entry.diskPath)
			if err != nil || string(body) != "public fixture: config.example.json" {
				t.Fatalf("config.json was not staged from the template: %q %v", body, err)
			}
			return
		}
	}
	t.Fatal("config.json template missing from release")
}
