package scanner

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Directories to exclude from scanning (matches Magento's behavior)
var excludeDirs = map[string]bool{
	"Test":         true,
	"tests":        true,
	"test":         true,
	"node_modules": true,
	".git":         true,
	"dev":          true,
}

// walkWithSymlinks walks a directory tree, following symlinks to directories
// It tracks visited directories by real path to avoid infinite loops
func walkWithSymlinks(root string, visited map[string]bool, fn filepath.WalkFunc) error {
	// Resolve the root to its real path
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil // Skip if we can't resolve
	}

	// Check for cycles based on the real path
	if visited[realRoot] {
		return nil
	}
	visited[realRoot] = true

	// Walk the REAL path, not the symlink path
	return filepath.Walk(realRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return fn(path, info, err)
		}

		// For directories, check excluded directories by name
		if info.IsDir() {
			name := info.Name()
			if excludeDirs[name] || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
		}

		// Check for symlinks (only for entries, not the root)
		if path != realRoot {
			linfo, lerr := os.Lstat(path)
			if lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
				// It's a symlink
				target, terr := filepath.EvalSymlinks(path)
				if terr != nil {
					return nil // Skip broken symlinks
				}

				targetInfo, tierr := os.Stat(target)
				if tierr != nil {
					return nil
				}

				if targetInfo.IsDir() {
					name := filepath.Base(path)
					if excludeDirs[name] || strings.HasPrefix(name, ".") {
						return nil
					}
					// Recursively walk the symlinked directory
					walkWithSymlinks(path, visited, fn)
					return nil // Continue with other entries
				}
			}
		}

		return fn(path, info, err)
	})
}

// ScanPHPFiles finds all PHP files in the given directory tree using parallel workers
func ScanPHPFiles(rootPath string, workers int) ([]string, error) {
	// Directories to scan (matches Magento's di:compile behavior)
	scanDirs := []string{
		filepath.Join(rootPath, "app", "code"),
		filepath.Join(rootPath, "vendor"),
		filepath.Join(rootPath, "lib"),
		filepath.Join(rootPath, "generated", "code"),
	}

	var allFiles []string
	var mu sync.Mutex

	// Use a simple parallel approach: each worker processes one root directory
	var wg sync.WaitGroup
	resultChan := make(chan []string, len(scanDirs))

	for _, dir := range scanDirs {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		wg.Add(1)
		go func(scanDir string) {
			defer wg.Done()
			files := scanDirectoryRecursive(scanDir, workers)
			resultChan <- files
		}(dir)
	}

	// Collect results in a separate goroutine
	go func() {
		wg.Wait()
		close(resultChan)
	}()

	for files := range resultChan {
		mu.Lock()
		allFiles = append(allFiles, files...)
		mu.Unlock()
	}

	return allFiles, nil
}

// scanDirectoryRecursive scans a directory tree for PHP files using a worker pool
func scanDirectoryRecursive(root string, workers int) []string {
	var allFiles []string
	var mu sync.Mutex

	// Collect all directories first (following symlinks)
	var dirs []string
	visited := make(map[string]bool)
	err := walkWithSymlinks(root, visited, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // Skip errors
		}

		if info.IsDir() {
			name := info.Name()
			// Skip excluded directories
			if excludeDirs[name] || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			dirs = append(dirs, path)
		}
		return nil
	})
	if err != nil {
		return nil
	}

	// Process directories in parallel
	dirChan := make(chan string, len(dirs))
	for _, d := range dirs {
		dirChan <- d
	}
	close(dirChan)

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for dir := range dirChan {
				entries, err := os.ReadDir(dir)
				if err != nil {
					continue
				}

				var localFiles []string
				for _, entry := range entries {
					if !entry.IsDir() && strings.HasSuffix(strings.ToLower(entry.Name()), ".php") {
						localFiles = append(localFiles, filepath.Join(dir, entry.Name()))
					}
				}

				if len(localFiles) > 0 {
					mu.Lock()
					allFiles = append(allFiles, localFiles...)
					mu.Unlock()
				}
			}
		}()
	}

	wg.Wait()
	return allFiles
}

// ScanDiXmlFiles finds all di.xml files in the given directory tree
func ScanDiXmlFiles(rootPath string) ([]string, error) {
	var files []string

	scanDirs := []string{
		filepath.Join(rootPath, "app", "code"),
		filepath.Join(rootPath, "vendor"),
	}

	for _, scanDir := range scanDirs {
		if _, err := os.Stat(scanDir); err != nil {
			continue
		}

		visited := make(map[string]bool)
		err := walkWithSymlinks(scanDir, visited, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return nil // Skip errors
			}

			// Skip excluded directories
			if info.IsDir() {
				name := info.Name()
				if excludeDirs[name] || strings.HasPrefix(name, ".") {
					return filepath.SkipDir
				}
				return nil
			}

			// Match di.xml files
			if info.Name() == "di.xml" {
				files = append(files, path)
			}

			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	return files, nil
}

// ScanExtensionAttributesXmlFiles finds all extension_attributes.xml files
func ScanExtensionAttributesXmlFiles(rootPath string) ([]string, error) {
	var files []string

	scanDirs := []string{
		filepath.Join(rootPath, "app", "code"),
		filepath.Join(rootPath, "vendor"),
	}

	for _, scanDir := range scanDirs {
		if _, err := os.Stat(scanDir); err != nil {
			continue
		}

		visited := make(map[string]bool)
		err := walkWithSymlinks(scanDir, visited, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return nil
			}

			if info.IsDir() {
				name := info.Name()
				if excludeDirs[name] || strings.HasPrefix(name, ".") {
					return filepath.SkipDir
				}
				return nil
			}

			if info.Name() == "extension_attributes.xml" {
				files = append(files, path)
			}

			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	return files, nil
}
