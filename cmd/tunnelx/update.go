package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const (
	repoOwner      = "Sirtheprogrammer"
	repoName       = "tunnel"
	updateCheckTTL = 6 * time.Hour
)

type updateCache struct {
	LastCheckedAt time.Time `json:"last_checked_at"`
	LatestVersion string    `json:"latest_version"`
}

func getUpdateCachePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".tunnelx", "update_check.json"), nil
}

func readUpdateCache() (*updateCache, error) {
	p, err := getUpdateCachePath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var uc updateCache
	if err := json.Unmarshal(data, &uc); err != nil {
		return nil, err
	}
	return &uc, nil
}

func writeUpdateCache(uc *updateCache) error {
	p, err := getUpdateCachePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(uc)
	if err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o600)
}

// fetchLatestVersion resolves the latest release tag from GitHub without using
// the rate-limited api.github.com endpoint.
func fetchLatestVersion(ctx context.Context) (string, error) {
	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	url := fmt.Sprintf("https://github.com/%s/%s/releases/latest", repoOwner, repoName)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "tunnelx/"+version)

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusMovedPermanently {
		loc := resp.Header.Get("Location")
		if loc != "" {
			parts := strings.Split(loc, "/")
			tag := parts[len(parts)-1]
			if tag != "" && tag != "latest" {
				return tag, nil
			}
		}
	}

	// Fallback to GitHub API
	apiClient := &http.Client{Timeout: 5 * time.Second}
	apiReq, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/latest", repoOwner, repoName), nil)
	if err != nil {
		return "", err
	}
	apiReq.Header.Set("User-Agent", "tunnelx/"+version)

	apiResp, err := apiClient.Do(apiReq)
	if err != nil {
		return "", err
	}
	defer apiResp.Body.Close()

	if apiResp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github api returned status %d", apiResp.StatusCode)
	}

	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(apiResp.Body).Decode(&payload); err != nil {
		return "", err
	}
	if payload.TagName == "" {
		return "", errors.New("empty tag_name in release payload")
	}
	return payload.TagName, nil
}

func parseSemver(v string) (major, minor, patch int, ok bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return 0, 0, 0, false
	}
	var err error
	major, err = strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, 0, false
	}
	minor, err = strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, 0, false
	}
	if len(parts) >= 3 {
		p := strings.Split(parts[2], "-")[0]
		patch, _ = strconv.Atoi(p)
	}
	return major, minor, patch, true
}

func isNewer(latest, current string) bool {
	if current == "" || current == "dev" {
		return false
	}
	lMaj, lMin, lPatch, lOk := parseSemver(latest)
	cMaj, cMin, cPatch, cOk := parseSemver(current)
	if !lOk || !cOk {
		return latest != current && latest != ""
	}

	if lMaj > cMaj {
		return true
	}
	if lMaj == cMaj && lMin > cMin {
		return true
	}
	if lMaj == cMaj && lMin == cMin && lPatch > cPatch {
		return true
	}
	return false
}

// checkUpdateCached returns the latest version if an update is available, using
// cache when valid and triggering an async refresh if stale.
func checkUpdateCached(ctx context.Context, currentVersion string) string {
	if currentVersion == "dev" {
		return ""
	}

	cache, _ := readUpdateCache()
	if cache != nil && isNewer(cache.LatestVersion, currentVersion) {
		return cache.LatestVersion
	}

	// If cache is stale or missing, refresh in background
	if cache == nil || time.Since(cache.LastCheckedAt) > updateCheckTTL {
		go func() {
			latest, err := fetchLatestVersion(context.Background())
			if err == nil && latest != "" {
				_ = writeUpdateCache(&updateCache{
					LastCheckedAt: time.Now(),
					LatestVersion: latest,
				})
			}
		}()
	}

	return ""
}

func printUpdateBanner(w io.Writer, current, latest string) {
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  ╭────────────────────────────────────────────────────────────╮")
	fmt.Fprintf(w, "  │  Update available: %-7s → %-30s│\n", current, latest)
	fmt.Fprintln(w, "  │  Run 'tunnelx update' to install the latest version.       │")
	fmt.Fprintln(w, "  ╰────────────────────────────────────────────────────────────╯")
	fmt.Fprintln(w)
}

func updateCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Check for and install the latest tunnelx release",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Current version: %s\n", version)
			fmt.Fprintln(out, "Checking for updates...")

			checkCtx, checkCancel := context.WithTimeout(cmd.Context(), 8*time.Second)
			latest, err := fetchLatestVersion(checkCtx)
			checkCancel()
			if err != nil {
				return fmt.Errorf("check latest version: %w", err)
			}

			_ = writeUpdateCache(&updateCache{
				LastCheckedAt: time.Now(),
				LatestVersion: latest,
			})

			if !force && !isNewer(latest, version) && version != "dev" {
				fmt.Fprintf(out, "✓ tunnelx is already up to date (%s)\n", version)
				return nil
			}

			fmt.Fprintf(out, "Found new version: %s\n", latest)
			fmt.Fprintf(out, "Downloading update for %s-%s...\n", runtime.GOOS, runtime.GOARCH)

			archiveExt := "tar.gz"
			if runtime.GOOS == "windows" {
				archiveExt = "zip"
			}

			assetName := fmt.Sprintf("tunnelx-%s-%s-%s.%s", latest, runtime.GOOS, runtime.GOARCH, archiveExt)
			downloadURL := fmt.Sprintf("https://github.com/%s/%s/releases/download/%s/%s", repoOwner, repoName, latest, assetName)

			dlCtx, dlCancel := context.WithTimeout(cmd.Context(), 3*time.Minute)
			defer dlCancel()
			req, err := http.NewRequestWithContext(dlCtx, "GET", downloadURL, nil)
			if err != nil {
				return err
			}
			req.Header.Set("User-Agent", "tunnelx/"+version)

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return fmt.Errorf("download %s: %w", downloadURL, err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("download failed with HTTP %d from %s", resp.StatusCode, downloadURL)
			}

			archiveData, err := io.ReadAll(resp.Body)
			if err != nil {
				return fmt.Errorf("read response body: %w", err)
			}

			binName := "tunnelx"
			if runtime.GOOS == "windows" {
				binName = "tunnelx.exe"
			}

			var newBin []byte
			if archiveExt == "zip" {
				newBin, err = extractZipFile(archiveData, binName)
			} else {
				newBin, err = extractTarGzFile(archiveData, binName)
			}
			if err != nil {
				return fmt.Errorf("extract binary from archive: %w", err)
			}

			execPath, err := os.Executable()
			if err != nil {
				return fmt.Errorf("locate current executable: %w", err)
			}
			execPath, err = filepath.EvalSymlinks(execPath)
			if err != nil {
				return fmt.Errorf("resolve executable symlink: %w", err)
			}

			if err := applyBinaryUpdate(execPath, newBin); err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), "\nCould not automatically replace binary:", err)
				fmt.Fprintln(cmd.ErrOrStderr(), "\nTo update manually, run:")
				if runtime.GOOS == "windows" {
					fmt.Fprintln(cmd.ErrOrStderr(), "  irm https://tl.codesky.tech/install.ps1 | iex")
				} else {
					fmt.Fprintln(cmd.ErrOrStderr(), "  curl -fsSL https://tl.codesky.tech/install.sh | bash")
				}
				return nil
			}

			fmt.Fprintf(out, "✓ Successfully updated tunnelx to %s!\n", latest)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "force update even if already up to date")
	return cmd
}

func extractZipFile(data []byte, filename string) ([]byte, error) {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	for _, f := range r.File {
		if filepath.Base(f.Name) == filename {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(rc)
		}
	}
	return nil, fmt.Errorf("file %s not found in zip archive", filename)
}

func extractTarGzFile(data []byte, filename string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if filepath.Base(hdr.Name) == filename {
			return io.ReadAll(tr)
		}
	}
	return nil, fmt.Errorf("file %s not found in tar.gz archive", filename)
}

func applyBinaryUpdate(targetPath string, newContent []byte) error {
	dir := filepath.Dir(targetPath)
	tmpFile, err := os.CreateTemp(dir, "tunnelx-update-*")
	if err != nil {
		return err
	}
	tmpName := tmpFile.Name()
	defer os.Remove(tmpName)

	if _, err := tmpFile.Write(newContent); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Chmod(0o755); err != nil && runtime.GOOS != "windows" {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}

	if runtime.GOOS == "windows" {
		oldPath := targetPath + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(targetPath, oldPath); err != nil {
			return fmt.Errorf("rename existing binary: %w", err)
		}
		if err := os.Rename(tmpName, targetPath); err != nil {
			// Try rollback
			_ = os.Rename(oldPath, targetPath)
			return fmt.Errorf("move new binary into place: %w", err)
		}
		_ = os.Remove(oldPath)
		return nil
	}

	return os.Rename(tmpName, targetPath)
}
