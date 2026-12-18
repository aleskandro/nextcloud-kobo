package pkg

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v2"
)

type Config struct {
	Remotes []Remote `yaml:"remotes"`

	// AutoUpdate is a flag that determines whether the application should check for updates on GitHub.
	AutoUpdate bool `yaml:"auto_update,omitempty"`
	// RepoOwner and RepoName are used to check for updates on GitHub. They default to aleskandro/nextcloud-kobo, but
	// can be changed to check for updates on a different repository.
	RepoOwner string `yaml:"repo_owner,omitempty"`
	RepoName  string `yaml:"repo_name,omitempty"`

	basePath   string `yaml:"-"`
	configPath string `yaml:"-"`
	configFile string `yaml:"-"`
}

type Remote struct {
	// URL can be either a full URL to a Nextcloud shared link or the NextCloud host URL
	// If URL is a shared link, the username is not required, and we will extract it from the URL
	URL string `yaml:"url"`
	// Username is the username to use for authentication. It is only required if URL is not a shared link, and you
	// want to authenticate with a specific username to sync a private folder
	Username string `yaml:"username,omitempty"`
	// Password is the password to use for authentication. It is only required if URL is a protected shared link, or
	// you want to authenticate as a specific user to sync a private folder.
	Password string `yaml:"password,omitempty"`
	// RemoteFolder is the folder on the remote server to sync.
	// If not specified, the root folder will be synced by default.
	// When syncing a shared link, this should not be set.
	RemoteFolder string `yaml:"remote_folder,omitempty"`
	// LocalPath is the local path to sync the remote folder to
	LocalPath string `yaml:"local_path"`

	// remoteURL is the parsed and processed URL that we will use to connect to the remote server
	remoteURL    *url.URL
	printableURL string
	// displayPath is the local path relative to the base path, to show to the reader. If the local path is the base
	// path itself, it is the name of the base path.
	displayPath string
}

func LoadConfig(configFilePath, basePath string) (*Config, error) {
	config := &Config{
		basePath: basePath,
	}
	config.configPath, config.configFile = filepath.Split(configFilePath)
	if config.RepoOwner == "" {
		config.RepoOwner = "aleskandro"
	}
	if config.RepoName == "" {
		config.RepoName = "nextcloud-kobo"
	}
	configFilePath = filepath.Clean(configFilePath)
	configFile, err := os.ReadFile(configFilePath)
	if err != nil {
		return nil, fmt.Errorf("error reading config file: %w", err)
	}

	err = yaml.Unmarshal(configFile, config)
	if err != nil {
		return nil, fmt.Errorf("error parsing config file: %w", err)
	}
	for i := range config.Remotes {
		err = config.Remotes[i].validateAndSetup(filepath.Clean(basePath))
		if err != nil {
			return nil, err
		}
	}
	if err = checkLocalPathsDoNotOverlap(config.Remotes); err != nil {
		return nil, err
	}

	return config, nil
}

// checkLocalPathsDoNotOverlap returns an error if two remotes sync to the same local folder, or if one syncs inside the
// local folder of another. A sync deletes the local files that are not on its remote, so such remotes would delete
// each other's files. The local paths must have been set up by validateAndSetup.
func checkLocalPathsDoNotOverlap(remotes []Remote) error {
	for i := range remotes {
		for j := i + 1; j < len(remotes); j++ {
			a, b := remotes[i].LocalPath, remotes[j].LocalPath
			if a == b {
				return fmt.Errorf("remotes %s and %s sync to the same local path %s", &remotes[i], &remotes[j], a)
			}
			if isInside(b, a) || isInside(a, b) {
				return fmt.Errorf("the local paths of remotes %s and %s are nested: %s and %s",
					&remotes[i], &remotes[j], a, b)
			}
		}
	}
	return nil
}

// isInside returns whether the clean path p is inside the clean directory dir.
func isInside(p, dir string) bool {
	return strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

func (r *Remote) validateAndSetup(basePath string) error {
	if r.URL == "" {
		return fmt.Errorf("URL is required")
	}
	if r.LocalPath == "" {
		return fmt.Errorf("local path is required")
	}
	// if URL is a shared link, username should not be set
	if r.Username != "" && strings.Contains(r.URL, "/s/") {
		return fmt.Errorf("username should not be set for shared links")
	}

	// if URL is a shared link, the remote folder should not be set
	if r.RemoteFolder != "" && strings.Contains(r.URL, "/s/") {
		return fmt.Errorf("remote folder should not be set for shared links")
	}

	// We set the remote folder to the root folder if it is not set (or it is a shared link)
	if r.RemoteFolder == "" {
		r.RemoteFolder = "/"
	}

	baseURL, err := url.Parse(r.URL)
	if err != nil {
		return fmt.Errorf("invalid URL: %s", r.URL)
	}

	// Nextcloud serves shared links and user accounts from different WebDAV endpoints: the public one handles the
	// username as a share ID, and rejects the credentials of an account
	webdavEndpoint := "public.php/webdav"
	if r.Username != "" {
		webdavEndpoint = "remote.php/webdav"
	}

	// Check if URL is a shared link (contains "/s/")
	if strings.Contains(baseURL.Path, "/s/") {
		parts := strings.Split(baseURL.Path, "/s/")
		if len(parts) < 2 || parts[1] == "" {
			return fmt.Errorf("invalid URL: %s", r.URL)
		}
		// Extract the username (share ID) from the URL
		r.Username = parts[1]
		// Remove "/index.php" if it exists in the path
		baseURL.Path = strings.Replace(parts[0], "/index.php", "", -1)
	}
	// Resolve the WebDAV endpoint relative to the base URL
	webdavPath, _ := url.Parse(webdavEndpoint)
	r.remoteURL = baseURL.ResolveReference(webdavPath)
	r.printableURL = fmt.Sprintf("%s:%s", r.remoteURL.Host, r.LocalPath)
	localPath := path.Join(basePath, r.LocalPath)
	// A sync deletes the local files that are not on the remote: syncing outside the base path could delete the
	// reader's own files, or the system's
	rel, err := filepath.Rel(basePath, localPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("local path %s is outside of %s", r.LocalPath, basePath)
	}
	r.LocalPath = localPath
	r.displayPath = rel
	if rel == "." {
		r.displayPath = path.Base(basePath)
	}

	return nil
}

func (r *Remote) String() string {
	return r.printableURL
}
