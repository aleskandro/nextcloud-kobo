package pkg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/google/go-github/v55/github"

	"github.com/studio-b12/gowebdav"
)

// maxFilesPerFolder is the maximum number of files listed for each folder in a toast.
const maxFilesPerFolder = 3

// syncedFolder holds the files updated by a sync in the local folder of a remote. name is the local path relative to
// the base path rather than its base name, as remotes may sync to folders with the same base name.
type syncedFolder struct {
	name  string
	files []string
}

func (n *NetworkConnectionReconciler) sync(ctx context.Context) {
	var (
		folders []syncedFolder
		err     error
	)
	checkNetworkCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err = checkNetwork(checkNetworkCtx); err != nil {
		log.Println("Network connection failed", err)
		if !errors.Is(err, networkConnectionFailedErr) {
			n.toastsChan <- toast{title: "Nextcloud: sync failed", message: err.Error()}
		}
		return
	}
	folders, err = n.syncRemotes(ctx)
	n.reportSync(ctx, folders, err)
	// Some files may have been updated even if the sync failed
	n.rescanBooks()
}

// reportSync logs the result of a sync and queues the toasts to show it. If the sync failed after updating some files,
// both the updated files and the failure are shown.
func (n *NetworkConnectionReconciler) reportSync(ctx context.Context, folders []syncedFolder, err error) {
	nUpdatedFiles := 0
	for _, folder := range folders {
		nUpdatedFiles += len(folder.files)
	}
	if nUpdatedFiles > 0 {
		n.toastsChan <- toast{title: syncedTitle(nUpdatedFiles), message: formatSyncedFiles(folders)}
	} else {
		log.Println("No files updated")
	}
	switch {
	case err == nil:
		log.Println("Sync successful")
	case ctx.Err() != nil:
		// The daemon is stopping, or a new connection is about to start another sync: this is not a failure
		log.Println("Sync interrupted", err)
	default:
		log.Println("An error occurred during synchronization", err)
		n.toastsChan <- toast{title: "Nextcloud: sync failed", message: err.Error()}
	}
}

func (n *NetworkConnectionReconciler) syncRemotes(ctx context.Context) (folders []syncedFolder, err error) {
	log.Println("Running sync")
	for _, r := range n.config.Remotes {
		if err = ctx.Err(); err != nil {
			log.Println("The context has been canceled. Interrupting...")
			err = ctx.Err()
			return
		}
		client := gowebdav.NewClient(r.remoteURL.String(), r.Username, r.Password)
		// 10 Mb/s * 4 min * 60 s/min * 1/8 B/b = 300 MB per file/book max with a 10 Mbps connection(?)
		client.SetTimeout(time.Minute * 4)
		var files []string
		files, err = n.syncFolder(client, ctx, r.RemoteFolder, r.LocalPath)
		// Some files may have been updated even if the sync failed later on
		folders = append(folders, syncedFolder{name: r.displayPath, files: files})
		if err != nil {
			log.Println("error syncing folder", r.String(), err)
			return folders, fmt.Errorf("error syncing folder %s: %s", r.String(), err)
		}
		log.Println("Synced remote", r.String())
	}
	return
}

func (n *NetworkConnectionReconciler) syncFolder(client *gowebdav.Client, ctx context.Context, remotePath, localPath string) (updatedFiles []string, err error) {
	var remoteFiles []os.FileInfo
	updatedFiles = []string{}
	remoteFiles, err = client.ReadDir(remotePath)
	if err != nil {
		return
	}

	if err = ensureDirExists(localPath); err != nil {
		return
	}
	localFileMap := make(map[string]string)
	for _, file := range remoteFiles {
		if ctx.Err() != nil {
			log.Println("The context has been canceled. Interrupting...")
			err = ctx.Err()
			return
		}
		remoteFilePath := path.Join(remotePath, file.Name())
		localFilePath := path.Join(localPath, file.Name())
		log.Println("Checking file", remoteFilePath, localFilePath)
		if file.IsDir() {
			log.Println(remoteFilePath, "is a dir. Executing recursion...", localFilePath)
			if err = ensureDirExists(localFilePath); err != nil {
				return
			}
			var updatedFilesRec []string
			localFileMap[localFilePath] = localFilePath
			updatedFilesRec, err = n.syncFolder(client, ctx, remoteFilePath, localFilePath)
			updatedFiles = append(updatedFiles, updatedFilesRec...)
			if err != nil {
				return
			}
		} else {
			localFileMap[localFilePath] = localFilePath
			if shouldDownloadFile(localFilePath, file.ModTime(), file.Size()) {
				if err = downloadFile(client, remoteFilePath, localFilePath); err != nil {
					return
				}
				updatedFiles = append(updatedFiles, localFilePath)
			} else {
				log.Println("Skipping file", remoteFilePath)
			}
		}
	}
	err = removeRemotelyDeletedFiles(localFileMap, localPath)
	return updatedFiles, err
}

func (n *NetworkConnectionReconciler) updateNow() {
	// Check the latest version on GitHub
	cli := github.NewClient(nil)
	release, _, err := cli.Repositories.GetLatestRelease(context.Background(),
		n.config.RepoOwner, n.config.RepoName)
	// If we can't get the latest release, don't update
	if err != nil {
		log.Println("Failed to get latest release", err)
		return
	}
	// get the latest updated version stored in the config
	version, err := os.ReadFile(path.Join(n.config.configPath, "version.txt"))
	if err != nil && !os.IsNotExist(err) {
		log.Println("Failed to read version file", err)
		return
	}
	if os.IsNotExist(err) {
		log.Println("Version file not found, updating to latest release")
	} else {
		log.Println("Current version:", string(version), "Latest version:", *release.TagName)
	}
	if string(version) == *release.TagName {
		log.Println("Already up to date")
		return
	}
	// Download the latest release
	asset := *release.Assets[0]
	resp, err := http.Get(*asset.BrowserDownloadURL)
	if err != nil {
		log.Println("Failed to download latest release", err)
		return
	}
	//nolint:errcheck
	defer resp.Body.Close()

	// Save the latest release to a file
	file, err := os.Create(path.Join(n.config.configPath, "nextcloud-kobo.tar.gz"))
	if err != nil {
		log.Println("Failed to create release file", err)
		return
	}
	//nolint:errcheck
	defer file.Close()

	_, err = io.Copy(file, resp.Body)
	if err != nil {
		log.Println("Failed to write release file:", err)
		return
	}
	// Write the latest release to a file
	versionFile, err := os.Create(path.Join(n.config.configPath, "version.txt"))
	if err != nil {
		log.Println("Failed to create version file", err)
		return
	}
	_, err = versionFile.Write([]byte(*release.TagName))
	if err != nil {
		log.Println("Failed to write version file", err)
		return
	}
	log.Println("Auto update successful")
	n.sendToastAndWait("Nextcloud: updating", "Installing version "+*release.TagName, toastSendTimeout)
	os.Exit(0) // Exit to restart the application
}

func checkNetwork(ctx context.Context) error {
	// Wait for the network to be fully connected
	for i := 0; i < 10; i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Check if a web request to google is successful
		client := &http.Client{
			Timeout: 5 * time.Second,
		}
		req, err := http.NewRequestWithContext(ctx, "GET", "https://www.google.com", nil)
		if err != nil {
			log.Println("Fatal error", err)
			return err
		}
		resp, err := client.Do(req)
		if err == nil && resp.StatusCode == 200 {
			log.Printf("HTTP request #%d/10 successful\n", i+1)
			//nolint:errcheck
			resp.Body.Close()
			return nil
		}
		log.Printf("HTTP request #%d/10 failed: %v\n", i+1, err)
		time.Sleep(time.Second)
	}
	return fmt.Errorf("network connection failed")
}

// syncedTitle returns the title of the toast shown when files have been synced.
func syncedTitle(nFiles int) string {
	if nFiles == 1 {
		return "Nextcloud: 1 file synced"
	}
	return fmt.Sprintf("Nextcloud: %d files synced", nFiles)
}

// formatSyncedFiles lists the names of the synced files, grouped by folder. Only the first maxFilesPerFolder files of
// each folder are listed, as a toast is too short-lived to read a long list. Folders with no synced files are omitted.
func formatSyncedFiles(folders []syncedFolder) string {
	var lines []string
	for _, folder := range folders {
		if len(folder.files) == 0 {
			continue
		}
		lines = append(lines, folder.name)
		for i, file := range folder.files {
			if i == maxFilesPerFolder {
				lines = append(lines, fmt.Sprintf("… and %d more", len(folder.files)-i))
				break
			}
			lines = append(lines, "• "+path.Base(file))
		}
	}
	return strings.Join(lines, "\n")
}

func downloadFile(client *gowebdav.Client, remoteFilePath, localFilePath string) error {
	log.Printf("Downloading file %s to %s\n", remoteFilePath, localFilePath)
	remoteFileReader, err := client.ReadStream(remoteFilePath) // Assuming ReadStream returns an io.ReadCloser
	if err != nil {
		return fmt.Errorf("error reading remote file %s: %w", remoteFilePath, err)
	}
	//nolint:errcheck
	defer remoteFileReader.Close()

	localFileWriter, err := os.Create(path.Clean(localFilePath))
	if err != nil {
		return fmt.Errorf("error creating local file %s: %w", localFilePath, err)
	}
	//nolint:errcheck
	defer localFileWriter.Close()

	if _, err = io.Copy(localFileWriter, remoteFileReader); err != nil {
		return fmt.Errorf("error writing to local file %s: %w", localFilePath, err)
	}
	log.Println("Downloaded file", localFilePath)
	return nil
}
