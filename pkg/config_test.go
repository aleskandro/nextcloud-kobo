package pkg

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLoadConfig(t *testing.T) {
	// Create temporary configuration file for testing
	configContent := `
remotes:
  - url: "http://example.com/s/xyz123"
    local_path: "sync_folder"
`
	tmpFile, err := os.CreateTemp("", "config*.yaml")
	assert.NoError(t, err)
	//nolint:errcheck
	defer os.Remove(tmpFile.Name())

	_, err = tmpFile.Write([]byte(configContent))
	assert.NoError(t, err)
	//nolint:errcheck
	tmpFile.Close()

	// Define base path for test
	basePath := "/base/path"

	// Test loading valid configuration
	config, err := LoadConfig(tmpFile.Name(), basePath)
	assert.NoError(t, err)
	assert.NotNil(t, config)
	assert.Equal(t, 1, len(config.Remotes))
	assert.Equal(t, "http://example.com/s/xyz123", config.Remotes[0].URL)
	assert.Equal(t, filepath.Join(basePath, "sync_folder"), config.Remotes[0].LocalPath)
	assert.Equal(t, "/", config.Remotes[0].RemoteFolder)
	assert.Equal(t, "xyz123", config.Remotes[0].Username)
	assert.Equal(t, "example.com:sync_folder", config.Remotes[0].String())

	// Test loading configuration with a non-existent file
	config, err = LoadConfig("nonexistent.yaml", basePath)
	assert.Error(t, err)
	assert.Nil(t, config)
	assert.Contains(t, err.Error(), "error reading config file")

	// Test loading configuration with invalid YAML content
	invalidConfigContent := `
remotes:
  - url: "http://example.com/s/xyz123"
    local_path: "sync_folder"
invalid_yaml
`
	tmpFile2, err := os.CreateTemp("", "config_invalid*.yaml")
	assert.NoError(t, err)
	//nolint:errcheck
	defer os.Remove(tmpFile2.Name())

	_, err = tmpFile2.Write([]byte(invalidConfigContent))
	assert.NoError(t, err)
	//nolint:errcheck
	tmpFile2.Close()

	config, err = LoadConfig(tmpFile2.Name(), basePath)
	assert.Error(t, err)
	assert.Nil(t, config)
	assert.Contains(t, err.Error(), "error parsing config file")
}

func TestRemote_validateAndSetup(t *testing.T) {
	basePath := "/base/path"

	// Test case with a valid shared link
	remote := &Remote{
		URL:       "http://example.com/s/xyz123",
		LocalPath: "sync_folder",
	}

	err := remote.validateAndSetup(basePath)
	assert.NoError(t, err)
	assert.Equal(t, "/", remote.RemoteFolder)
	assert.Equal(t, "xyz123", remote.Username)
	assert.Equal(t, filepath.Join(basePath, "sync_folder"), remote.LocalPath)
	assert.Equal(t, "example.com:sync_folder", remote.String())
	assert.Equal(t, "http://example.com/public.php/webdav", remote.remoteURL.String())

	// Test case with a user account
	remote = &Remote{
		URL:          "http://example.com/",
		Username:     "user",
		Password:     "password",
		RemoteFolder: "/Shared/eBooks",
		LocalPath:    "sync_folder",
	}

	err = remote.validateAndSetup(basePath)
	assert.NoError(t, err)
	assert.Equal(t, "/Shared/eBooks", remote.RemoteFolder)
	assert.Equal(t, "user", remote.Username)
	assert.Equal(t, "http://example.com/remote.php/webdav", remote.remoteURL.String())

	// Test case with missing URL
	remote = &Remote{
		LocalPath: "sync_folder",
	}

	err = remote.validateAndSetup(basePath)
	assert.Error(t, err)
	assert.Equal(t, "URL is required", err.Error())

	// Test case with missing local path
	remote = &Remote{
		URL: "http://example.com/s/xyz123",
	}

	err = remote.validateAndSetup(basePath)
	assert.Error(t, err)
	assert.Equal(t, "local path is required", err.Error())

	// Test case with username set for a shared link
	remote = &Remote{
		URL:       "http://example.com/s/xyz123",
		Username:  "user",
		LocalPath: "sync_folder",
	}

	err = remote.validateAndSetup(basePath)
	assert.Error(t, err)
	assert.Equal(t, "username should not be set for shared links", err.Error())

	// Test case with remote folder set for a shared link
	remote = &Remote{
		URL:          "http://example.com/s/xyz123",
		RemoteFolder: "should_not_set",
		LocalPath:    "sync_folder",
	}

	err = remote.validateAndSetup(basePath)
	assert.Error(t, err)
	assert.Equal(t, "remote folder should not be set for shared links", err.Error())

	// Test case with invalid URL
	remote = &Remote{
		URL:       "://invalid-url",
		LocalPath: "sync_folder",
	}

	err = remote.validateAndSetup(basePath)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid URL")
}

func TestCheckLocalPathsDoNotOverlap(t *testing.T) {
	tests := []struct {
		name       string
		localPaths []string
		wantErr    string
	}{
		{"Single remote", []string{"Books"}, ""},
		{"Distinct folders", []string{"Books", "Comics"}, ""},
		{"Same base name in distinct folders", []string{"alice/Books", "bob/Books"}, ""},
		{"Common prefix is not nesting", []string{"Books", "Books2"}, ""},
		{"Same folder", []string{"Books", "Comics", "Books"}, "same local path /base/path/Books"},
		{"Same folder written differently", []string{"Books", "./Books/"}, "same local path /base/path/Books"},
		{"Nested folder", []string{"Books", "Books/SF"}, "nested: /base/path/Books and /base/path/Books/SF"},
		{"Parent folder after child", []string{"Books/SF", "Books"}, "nested"},
		{"Base folder", []string{".", "Books"}, "nested"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			remotes := make([]Remote, len(tt.localPaths))
			for i, localPath := range tt.localPaths {
				remotes[i] = Remote{URL: "http://example.com/s/xyz123", LocalPath: localPath}
				assert.NoError(t, remotes[i].validateAndSetup("/base/path"))
			}
			err := checkLocalPathsDoNotOverlap(remotes)
			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
		})
	}
}

func TestLoadConfigRejectsOverlappingLocalPaths(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	assert.NoError(t, os.WriteFile(configFile, []byte(`
remotes:
  - url: "http://example.com/s/abc"
    local_path: "Books"
  - url: "http://example.com/s/def"
    local_path: "Books"
`), 0o600))
	config, err := LoadConfig(configFile, "/base/path")
	assert.Nil(t, config)
	assert.ErrorContains(t, err, "same local path")
}

func TestRemote_validateAndSetup_DisplayPath(t *testing.T) {
	for localPath, expected := range map[string]string{
		"Books":          "Books",
		"./alice/Books/": "alice/Books",
		".":              "nextcloud",
	} {
		remote := &Remote{URL: "http://example.com/s/xyz123", LocalPath: localPath}
		assert.NoError(t, remote.validateAndSetup("/mnt/onboard/nextcloud"))
		assert.Equal(t, expected, remote.displayPath, localPath)
	}
}

func TestRemote_validateAndSetup_LocalPathOutsideBasePath(t *testing.T) {
	for localPath, wantErr := range map[string]bool{
		"Books":          false,
		".":              false,
		"Books/../Comic": false,
		"/Books":         false, // relative to the base path all the same
		"..":             true,
		"../":            true,
		"Books/../..":    true,
		"../../..":       true,
		"../nextcloud2":  true,
	} {
		remote := &Remote{URL: "http://example.com/s/xyz123", LocalPath: localPath}
		err := remote.validateAndSetup("/mnt/onboard/nextcloud")
		if wantErr {
			assert.ErrorContains(t, err, "is outside of /mnt/onboard/nextcloud", localPath)
		} else {
			assert.NoError(t, err, localPath)
		}
	}
}
