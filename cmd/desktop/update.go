package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/logger"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/mod/semver"
)

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type githubRelease struct {
	TagName string        `json:"tag_name"`
	HTMLURL string        `json:"html_url"`
	Assets  []githubAsset `json:"assets"`
}

// releaseVersion is the comparable part of a WeKnora-Plus release tag. The
// upstream X.Y.Z is compared first; for the same upstream base, a release with
// an rN suffix is newer than one without it, and larger rN wins.
type releaseVersion struct {
	major, minor, patch int
	sequence            int
	hasSequence         bool
}

func parseReleaseVersion(value string) (releaseVersion, bool) {
	value = strings.TrimPrefix(value, "weknora-plus-")
	value = strings.TrimPrefix(value, "v")
	if i := strings.IndexByte(value, '+'); i >= 0 {
		value = value[:i]
	}

	var parsed releaseVersion
	if i := strings.LastIndex(value, "-r"); i >= 0 {
		if sequence, err := strconv.Atoi(value[i+2:]); err == nil {
			parsed.sequence = sequence
			parsed.hasSequence = true
			value = value[:i]
		}
	}
	if i := strings.IndexByte(value, '-'); i >= 0 {
		value = value[:i]
	}
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return releaseVersion{}, false
	}
	numbers := make([]int, 3)
	for i, part := range parts {
		number, err := strconv.Atoi(part)
		if err != nil {
			return releaseVersion{}, false
		}
		numbers[i] = number
	}
	parsed.major, parsed.minor, parsed.patch = numbers[0], numbers[1], numbers[2]
	return parsed, true
}

// normalizeReleaseTag accepts both the historical "vX.Y.Z" tags and the
// fork's "weknora-plus-vX.Y.Z-rN" tags without double-prefixing the latter.
func normalizeReleaseTag(tag string) string {
	if strings.HasPrefix(tag, "v") || strings.HasPrefix(tag, "weknora-plus-v") {
		return tag
	}
	return "v" + tag
}

func compareReleaseVersions(a, b releaseVersion) int {
	if a.major != b.major {
		if a.major > b.major {
			return 1
		}
		return -1
	}
	if a.minor != b.minor {
		if a.minor > b.minor {
			return 1
		}
		return -1
	}
	if a.patch != b.patch {
		if a.patch > b.patch {
			return 1
		}
		return -1
	}
	if a.hasSequence != b.hasSequence {
		if a.hasSequence {
			return 1
		}
		return -1
	}
	if a.sequence > b.sequence {
		return 1
	}
	if a.sequence < b.sequence {
		return -1
	}
	return 0
}

func isNewerRelease(latest, current string) bool {
	latestVersion, latestOK := parseReleaseVersion(latest)
	currentVersion, currentOK := parseReleaseVersion(current)
	if latestOK && currentOK {
		return compareReleaseVersions(latestVersion, currentVersion) > 0
	}

	latestSemver := latest
	if !strings.HasPrefix(latestSemver, "v") {
		latestSemver = "v" + latestSemver
	}
	currentSemver := current
	if !strings.HasPrefix(currentSemver, "v") {
		currentSemver = "v" + currentSemver
	}
	return semver.IsValid(latestSemver) && semver.IsValid(currentSemver) &&
		semver.Compare(latestSemver, currentSemver) > 0
}

func checkUpdate(ctx context.Context, currentVersion string, showUpToDate bool, autoDownload bool) {
	go func() {
		if currentVersion == "unknown" || currentVersion == "" {
			if showUpToDate {
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.InfoDialog,
					Title:         "Check for Updates",
					Message:       "Unable to determine the current version. Cannot check for updates.",
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}

		if !strings.HasPrefix(currentVersion, "v") {
			currentVersion = "v" + currentVersion
		}

		client := &http.Client{Timeout: 10 * time.Second}
		req, err := http.NewRequest("GET", "https://api.github.com/repos/MisonL/WeKnora-Plus/releases/latest", nil)
		if err != nil {
			logger.Warnf(context.Background(), "Check update failed: %v", err)
			return
		}

		// Add User-Agent header which is required/recommended by GitHub API
		req.Header.Set("User-Agent", "WeKnora-Plus-Lite-Desktop-App")

		// Add Authorization header if GITHUB_TOKEN is present to increase rate limit
		if token := os.Getenv("GITHUB_TOKEN"); token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}

		resp, err := client.Do(req)
		if err != nil {
			logger.Warnf(context.Background(), "Check update failed: %v", err)
			if showUpToDate {
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Check Update Failed",
					Message:       fmt.Sprintf("Failed to connect to GitHub to check for updates:\n%v", err),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			logger.Warnf(context.Background(), "GitHub API returned status code: %d", resp.StatusCode)
			if showUpToDate {
				msg := fmt.Sprintf("GitHub API returned an unexpected status code: %d", resp.StatusCode)
				if resp.StatusCode == 403 {
					msg = "GitHub API rate limit exceeded. Please try again later."
				}
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Check Update Failed",
					Message:       msg,
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}

		var release githubRelease
		if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
			logger.Warnf(context.Background(), "Failed to parse release info: %v", err)
			return
		}

		// parseReleaseVersion strips the fork prefix itself; adding a
		// leading "v" here would produce "vweknora-plus-..." and make a
		// real r34 tag unparseable.
		latestVersion := normalizeReleaseTag(release.TagName)

		if isNewerRelease(latestVersion, currentVersion) {
				assetURL, assetName := findBestAsset(release.Assets, runtime.GOOS, runtime.GOARCH)

				if autoDownload && assetURL != "" {
					// Silent download in background
					downloadAndInstall(ctx, assetURL, assetName, currentVersion, latestVersion, true)
					return
				}

				msg := fmt.Sprintf("A new version of WeKnora-Plus Lite is available!\n\nCurrent version: %s\nLatest version: %s\n\nWould you like to download it now?", currentVersion, latestVersion)
				choice, _ := wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.InfoDialog,
					Title:         "Update Available",
					Message:       msg,
					Buttons:       []string{"Download", "Cancel"},
					DefaultButton: "Download",
				})
				if choice == "Download" {
					if assetURL != "" {
						downloadAndInstall(ctx, assetURL, assetName, currentVersion, latestVersion, false)
					} else {
						// Fallback to opening the release page if no specific asset is found
						wailsruntime.BrowserOpenURL(ctx, release.HTMLURL)
					}
				}
				return
		}

		if showUpToDate {
			wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
				Type:          wailsruntime.InfoDialog,
				Title:         "Up to Date",
				Message:       fmt.Sprintf("You are using the latest version of WeKnora-Plus Lite.\n\nCurrent version: %s", currentVersion),
				Buttons:       []string{"OK"},
				DefaultButton: "OK",
			})
		}
	}()
}

func findBestAsset(assets []githubAsset, goos, goarch string) (string, string) {
	osKeyword := ""
	switch goos {
	case "darwin":
		osKeyword = "mac"
	case "windows":
		osKeyword = "win"
	case "linux":
		osKeyword = "linux"
	}

	archKeyword := ""
	switch goarch {
	case "amd64":
		archKeyword = "amd64"
	case "arm64":
		archKeyword = "arm64"
	}

	// 1. Try to match both OS and Arch
	for _, asset := range assets {
		name := strings.ToLower(asset.Name)
		if strings.Contains(name, osKeyword) && (strings.Contains(name, archKeyword) || strings.Contains(name, "universal") || strings.Contains(name, "aarch64")) {
			return asset.BrowserDownloadURL, asset.Name
		}
	}

	// 2. Try to match OS only (e.g. universal binaries without arch in name)
	for _, asset := range assets {
		name := strings.ToLower(asset.Name)
		if strings.Contains(name, osKeyword) {
			return asset.BrowserDownloadURL, asset.Name
		}
	}

	// 3. MacOS specific fallback (e.g. .dmg)
	if goos == "darwin" {
		for _, asset := range assets {
			if strings.HasSuffix(strings.ToLower(asset.Name), ".dmg") {
				return asset.BrowserDownloadURL, asset.Name
			}
		}
	}

	// 4. Windows specific fallback (e.g. .exe)
	if goos == "windows" {
		for _, asset := range assets {
			if strings.HasSuffix(strings.ToLower(asset.Name), ".exe") {
				return asset.BrowserDownloadURL, asset.Name
			}
		}
	}

	return "", ""
}

func downloadAndInstall(ctx context.Context, url string, filename string, currentVersion string, latestVersion string, silent bool) {
	tempDir := os.TempDir()
	savePath := filepath.Join(tempDir, filename)

	go func() {
		logger.Infof(context.Background(), "Starting download from %s to %s", url, savePath)
		resp, err := http.Get(url)
		if err != nil {
			logger.Warnf(context.Background(), "Download failed: %v", err)
			if !silent {
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Download Failed",
					Message:       fmt.Sprintf("Failed to download the update:\n%v", err),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			logger.Warnf(context.Background(), "Download failed, server returned status: %d", resp.StatusCode)
			if !silent {
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Download Failed",
					Message:       fmt.Sprintf("Server returned status: %d", resp.StatusCode),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}

		out, err := os.Create(savePath)
		if err != nil {
			logger.Warnf(context.Background(), "Failed to create file for download: %v", err)
			if !silent {
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Save Failed",
					Message:       fmt.Sprintf("Failed to save the update file:\n%v", err),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}
		defer out.Close()

		_, err = io.Copy(out, resp.Body)
		if err != nil {
			logger.Warnf(context.Background(), "Error occurred during download copying: %v", err)
			if !silent {
				wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
					Type:          wailsruntime.ErrorDialog,
					Title:         "Download Error",
					Message:       fmt.Sprintf("An error occurred while downloading:\n%v", err),
					Buttons:       []string{"OK"},
					DefaultButton: "OK",
				})
			}
			return
		}

		logger.Infof(context.Background(), "Download completed successfully: %s", savePath)

		// Prompt user to restart
		choice, _ := wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
			Type:          wailsruntime.InfoDialog,
			Title:         "Update Ready",
			Message:       fmt.Sprintf("WeKnora-Plus Lite %s has been downloaded successfully.\n\nWould you like to restart and install the new version now?", latestVersion),
			Buttons:       []string{"Restart Now", "Later"},
			DefaultButton: "Restart Now",
		})

		if choice == "Restart Now" {
			applyUpdateAndRestart(ctx, savePath)
		}
	}()
}

// desktopAboutVersion 优先使用构建脚本注入的 handler.Version，否则尝试读取仓库根目录 VERSION（本地 wails dev 等未带 ldflags 时）。
func desktopAboutVersion() string {
	if v := strings.TrimSpace(handler.Version); v != "" && v != "unknown" {
		return v
	}
	for _, p := range []string{
		"VERSION",
		filepath.Join("..", "..", "VERSION"),
		filepath.Join("..", "..", "..", "VERSION"),
	} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if v := strings.TrimSpace(string(b)); v != "" {
			return v
		}
	}
	return "unknown"
}

// applyUpdateAndRestart applies the downloaded update and restarts the application
func applyUpdateAndRestart(ctx context.Context, savePath string) {
	if runtime.GOOS == "windows" {
		scriptPath := filepath.Join(os.TempDir(), "weknora_update.bat")
		execPath, err := os.Executable()
		if err != nil {
			logger.Warnf(context.Background(), "Failed to get executable path: %v", err)
			return
		}
		scriptContent := fmt.Sprintf(`@echo off
timeout /t 2 /nobreak
start /wait "" "%s" /S
start "" "%s"
del "%%~f0"
`, savePath, execPath)
		os.WriteFile(scriptPath, []byte(scriptContent), 0755)

		cmd := exec.Command("cmd.exe", "/C", "start", "/b", scriptPath)
		cmd.Start()
		wailsruntime.Quit(ctx)

	} else if runtime.GOOS == "darwin" {
		if strings.HasSuffix(strings.ToLower(savePath), ".dmg") {
			go func() {
				execPath, err := os.Executable()
				if err != nil {
					logger.Warnf(context.Background(), "Failed to get executable path: %v", err)
					exec.Command("open", savePath).Start()
					wailsruntime.Quit(ctx)
					return
				}

				appBundlePath := filepath.Dir(filepath.Dir(filepath.Dir(execPath)))
				if !strings.HasSuffix(appBundlePath, ".app") {
					exec.Command("open", savePath).Start()
					wailsruntime.Quit(ctx)
					return
				}

				mountPoint := filepath.Join(os.TempDir(), "WeKnoraUpdateMount")
				os.MkdirAll(mountPoint, 0755)

				cmdMount := exec.Command("hdiutil", "attach", savePath, "-mountpoint", mountPoint, "-nobrowse", "-quiet")
				if err := cmdMount.Run(); err != nil {
					logger.Warnf(context.Background(), "Failed to mount dmg: %v", err)
					exec.Command("open", savePath).Start()
					wailsruntime.Quit(ctx)
					return
				}

				entries, err := os.ReadDir(mountPoint)
				if err != nil {
					exec.Command("hdiutil", "detach", mountPoint, "-force").Run()
					exec.Command("open", savePath).Start()
					wailsruntime.Quit(ctx)
					return
				}

				var newAppPath string
				for _, entry := range entries {
					if strings.HasSuffix(entry.Name(), ".app") {
						newAppPath = filepath.Join(mountPoint, entry.Name())
						break
					}
				}

				if newAppPath == "" {
					exec.Command("hdiutil", "detach", mountPoint, "-force").Run()
					exec.Command("open", savePath).Start()
					wailsruntime.Quit(ctx)
					return
				}

				appDir := filepath.Dir(appBundlePath)
				scriptPath := filepath.Join(os.TempDir(), "weknora_update.sh")
				scriptContent := fmt.Sprintf(`#!/bin/bash
sleep 2
if ! (rm -rf "%s" && cp -a "%s" "%s"); then
    osascript -e "do shell script \"rm -rf \\\"%s\\\" && cp -a \\\"%s\\\" \\\"%s\\\"\" with administrator privileges"
fi
hdiutil detach "%s" -force
open "%s"
rm "$0"
`, appBundlePath, newAppPath, appDir, appBundlePath, newAppPath, appDir, mountPoint, appBundlePath)

				os.WriteFile(scriptPath, []byte(scriptContent), 0755)

				exec.Command("bash", scriptPath).Start()
				wailsruntime.Quit(ctx)
			}()
		} else {
			exec.Command("open", savePath).Start()
			wailsruntime.Quit(ctx)
		}
	} else {
		exec.Command("xdg-open", savePath).Start()
		wailsruntime.Quit(ctx)
	}
}
