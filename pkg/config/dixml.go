package config

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"magento-di-compile/pkg/scanner"
)

// DiConfig holds all DI configuration from di.xml files
type DiConfig struct {
	Plugins      map[string][]PluginConfig // className -> plugins
	Preferences  map[string]string         // interface -> implementation
	VirtualTypes map[string]VirtualType    // virtualTypeName -> config
	Types        map[string]TypeConfig     // className -> arguments/config
	mu           sync.Mutex
}

// PluginConfig represents a plugin definition
type PluginConfig struct {
	Name     string
	Type     string // Plugin class name
	SortOrder int
	Disabled bool
	Methods  []string // Methods this plugin intercepts (before, after, around)
}

// VirtualType represents a virtual type definition
type VirtualType struct {
	Name      string
	Type      string
	Arguments map[string]string
}

// TypeConfig represents type configuration with arguments
type TypeConfig struct {
	Name      string
	Arguments map[string]ArgumentConfig
	Shared    bool
}

// ArgumentConfig represents a constructor argument configuration
type ArgumentConfig struct {
	Name  string
	Type  string // object, string, array, etc.
	Value string
}

// XML structures for parsing di.xml
type diXML struct {
	XMLName     xml.Name          `xml:"config"`
	Preferences []xmlPreference   `xml:"preference"`
	Types       []xmlType         `xml:"type"`
	VirtualTypes []xmlVirtualType `xml:"virtualType"`
}

type xmlPreference struct {
	For  string `xml:"for,attr"`
	Type string `xml:"type,attr"`
}

type xmlType struct {
	Name    string      `xml:"name,attr"`
	Shared  string      `xml:"shared,attr"`
	Plugins []xmlPlugin `xml:"plugin"`
	Arguments xmlArguments `xml:"arguments"`
}

type xmlPlugin struct {
	Name      string `xml:"name,attr"`
	Type      string `xml:"type,attr"`
	SortOrder string `xml:"sortOrder,attr"`
	Disabled  string `xml:"disabled,attr"`
}

type xmlVirtualType struct {
	Name      string       `xml:"name,attr"`
	Type      string       `xml:"type,attr"`
	Shared    string       `xml:"shared,attr"`
	Arguments xmlArguments `xml:"arguments"`
}

type xmlArguments struct {
	Arguments []xmlArgument `xml:"argument"`
}

type xmlArgument struct {
	Name  string `xml:"name,attr"`
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
	Items []xmlItem `xml:"item"`
}

type xmlItem struct {
	Name  string `xml:"name,attr"`
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

// Regex patterns for finding proxy/factory references
var (
	proxyRe   = regexp.MustCompile(`\\?([A-Za-z0-9_\\]+)\\Proxy`)
	factoryRe = regexp.MustCompile(`\\?([A-Za-z0-9_\\]+)Factory`)
)

// BuiltInFactories lists PHP built-in classes that commonly need factories in Magento
var BuiltInFactories = []string{
	"DOMDocument",
	"DateTime",
	"DateTimeImmutable",
	"DateInterval",
	"DateTimeZone",
	"SplFileInfo",
	"SplFileObject",
	"ArrayObject",
	"ArrayIterator",
	"RecursiveArrayIterator",
	"RecursiveIteratorIterator",
	"DirectoryIterator",
	"RecursiveDirectoryIterator",
	"FilesystemIterator",
	"GlobIterator",
	"RegexIterator",
	"RecursiveRegexIterator",
	"ZipArchive",
	"XMLReader",
	"XMLWriter",
	"SimpleXMLElement",
}

// ParseDiXmlFiles parses all di.xml files and merges configuration
func ParseDiXmlFiles(rootPath string, workers int) (*DiConfig, error) {
	config := &DiConfig{
		Plugins:      make(map[string][]PluginConfig),
		Preferences:  make(map[string]string),
		VirtualTypes: make(map[string]VirtualType),
		Types:        make(map[string]TypeConfig),
	}

	// Find all di.xml files
	files, err := scanner.ScanDiXmlFiles(rootPath)
	if err != nil {
		return nil, err
	}

	// Parse files in parallel
	var wg sync.WaitGroup
	fileChan := make(chan string, len(files))

	for _, f := range files {
		fileChan <- f
	}
	close(fileChan)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for file := range fileChan {
				parseDiXmlFile(file, config)
			}
		}()
	}

	wg.Wait()
	return config, nil
}

func parseDiXmlFile(filePath string, config *DiConfig) error {
	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer file.Close()

	var di diXML
	decoder := xml.NewDecoder(file)
	if err := decoder.Decode(&di); err != nil {
		// Skip invalid XML files
		return nil
	}

	// Determine area from path
	area := getAreaFromPath(filePath)

	config.mu.Lock()
	defer config.mu.Unlock()

	// Process preferences
	for _, pref := range di.Preferences {
		forClass := normalizeClassName(pref.For)
		typeClass := normalizeClassName(pref.Type)
		// Later preferences override earlier ones (area-specific override global)
		if area != "global" || config.Preferences[forClass] == "" {
			config.Preferences[forClass] = typeClass
		}
	}

	// Process types and plugins
	for _, t := range di.Types {
		typeName := normalizeClassName(t.Name)

		// Process plugins
		for _, p := range t.Plugins {
			if p.Disabled == "true" {
				continue
			}

			plugin := PluginConfig{
				Name:     p.Name,
				Type:     normalizeClassName(p.Type),
				Disabled: p.Disabled == "true",
			}

			config.Plugins[typeName] = append(config.Plugins[typeName], plugin)
		}

		// Process arguments for proxy/factory detection
		processArguments(t.Arguments, config)
	}

	// Process virtual types
	for _, vt := range di.VirtualTypes {
		vtName := normalizeClassName(vt.Name)
		config.VirtualTypes[vtName] = VirtualType{
			Name: vtName,
			Type: normalizeClassName(vt.Type),
		}

		// Process arguments for proxy/factory detection
		processArguments(vt.Arguments, config)
	}

	return nil
}

func processArguments(args xmlArguments, config *DiConfig) {
	for _, arg := range args.Arguments {
		if arg.Type == "object" {
			value := strings.TrimSpace(arg.Value)
			// Track proxy and factory references
			if proxyRe.MatchString(value) || factoryRe.MatchString(value) {
				typeName := normalizeClassName(value)
				if _, exists := config.Types[typeName]; !exists {
					config.Types[typeName] = TypeConfig{Name: typeName}
				}
			}
		}

		// Check items for object references too
		for _, item := range arg.Items {
			if item.Type == "object" {
				value := strings.TrimSpace(item.Value)
				if value != "" {
					typeName := normalizeClassName(value)
					if _, exists := config.Types[typeName]; !exists {
						config.Types[typeName] = TypeConfig{Name: typeName}
					}
				}
			}
		}
	}
}

func getAreaFromPath(path string) string {
	// Check if path contains area-specific directory
	if strings.Contains(path, "/etc/frontend/") {
		return "frontend"
	}
	if strings.Contains(path, "/etc/adminhtml/") {
		return "adminhtml"
	}
	if strings.Contains(path, "/etc/webapi_rest/") {
		return "webapi_rest"
	}
	if strings.Contains(path, "/etc/webapi_soap/") {
		return "webapi_soap"
	}
	if strings.Contains(path, "/etc/graphql/") {
		return "graphql"
	}
	if strings.Contains(path, "/etc/crontab/") {
		return "crontab"
	}
	return "global"
}

func normalizeClassName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.TrimPrefix(name, "\\")
	return name
}

// GetProxyClasses returns all classes that need proxy generation
func (c *DiConfig) GetProxyClasses() []string {
	var proxies []string
	seen := make(map[string]bool)

	for typeName := range c.Types {
		if proxyRe.MatchString(typeName) && !seen[typeName] {
			proxies = append(proxies, typeName)
			seen[typeName] = true
		}
	}

	return proxies
}

// GetFactoryClasses returns all classes that need factory generation
func (c *DiConfig) GetFactoryClasses() []string {
	var factories []string
	seen := make(map[string]bool)

	for typeName := range c.Types {
		if factoryRe.MatchString(typeName) && !seen[typeName] {
			factories = append(factories, typeName)
			seen[typeName] = true
		}
	}

	return factories
}

// GetAreaConfig returns configuration specific to an area
func (c *DiConfig) GetAreaConfig(rootPath, area string) (*DiConfig, error) {
	areaConfig := &DiConfig{
		Plugins:      make(map[string][]PluginConfig),
		Preferences:  make(map[string]string),
		VirtualTypes: make(map[string]VirtualType),
		Types:        make(map[string]TypeConfig),
	}

	// Find area-specific di.xml files
	areaPath := filepath.Join("etc", area)
	files, err := scanner.ScanDiXmlFiles(rootPath)
	if err != nil {
		return nil, err
	}

	// Filter to area-specific files and global files
	var areaFiles []string
	for _, f := range files {
		if strings.Contains(f, "/etc/di.xml") || strings.Contains(f, areaPath) {
			areaFiles = append(areaFiles, f)
		}
	}

	// Parse filtered files
	for _, f := range areaFiles {
		parseDiXmlFile(f, areaConfig)
	}

	return areaConfig, nil
}
