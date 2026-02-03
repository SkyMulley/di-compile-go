package config

import (
	"encoding/xml"
	"os"
	"strings"
	"sync"

	"magento-di-compile/pkg/scanner"
)

// ExtensionAttribute represents a single extension attribute
type ExtensionAttribute struct {
	Code string // attribute code (e.g., "website_ids")
	Type string // PHP type (e.g., "int[]", "Magento\Catalog\Api\Data\CategoryLinkInterface[]")
}

// ExtensionAttributesConfig holds parsed extension attributes configuration
type ExtensionAttributesConfig struct {
	// InterfacesWithExtensions maps interface name -> true for all interfaces that have extension attributes defined
	InterfacesWithExtensions map[string]bool
	// Attributes maps interface name -> list of extension attributes
	Attributes map[string][]ExtensionAttribute
	mu         sync.Mutex
}

// XML structures for parsing extension_attributes.xml
type extensionAttributesXML struct {
	XMLName             xml.Name                    `xml:"config"`
	ExtensionAttributes []xmlExtensionAttributes    `xml:"extension_attributes"`
}

type xmlExtensionAttributes struct {
	For        string              `xml:"for,attr"`
	Attributes []xmlExtAttribute   `xml:"attribute"`
}

type xmlExtAttribute struct {
	Code string `xml:"code,attr"`
	Type string `xml:"type,attr"`
}

// ParseExtensionAttributesXmlFiles parses all extension_attributes.xml files
func ParseExtensionAttributesXmlFiles(rootPath string, workers int) (*ExtensionAttributesConfig, error) {
	config := &ExtensionAttributesConfig{
		InterfacesWithExtensions: make(map[string]bool),
		Attributes:               make(map[string][]ExtensionAttribute),
	}

	// Find all extension_attributes.xml files
	files, err := scanner.ScanExtensionAttributesXmlFiles(rootPath)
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
				parseExtensionAttributesFile(file, config)
			}
		}()
	}

	wg.Wait()
	return config, nil
}

func parseExtensionAttributesFile(filePath string, config *ExtensionAttributesConfig) error {
	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer file.Close()

	var extAttrs extensionAttributesXML
	decoder := xml.NewDecoder(file)
	if err := decoder.Decode(&extAttrs); err != nil {
		// Skip invalid XML files
		return nil
	}

	config.mu.Lock()
	defer config.mu.Unlock()

	// Process extension attributes
	for _, ea := range extAttrs.ExtensionAttributes {
		if ea.For != "" {
			interfaceName := normalizeClassName(ea.For)
			config.InterfacesWithExtensions[interfaceName] = true

			// Store the attribute details
			for _, attr := range ea.Attributes {
				if attr.Code != "" && attr.Type != "" {
					config.Attributes[interfaceName] = append(config.Attributes[interfaceName], ExtensionAttribute{
						Code: attr.Code,
						Type: attr.Type,
					})
				}
			}
		}
	}

	return nil
}

// GetExtensionFactories returns the list of factory classes needed for extension attributes
// For each interface with extension attributes, Magento generates:
// - {Interface}Extension class
// - {Interface}ExtensionInterface interface
// - {Interface}ExtensionFactory factory
// - {Interface}ExtensionInterfaceFactory factory
func (c *ExtensionAttributesConfig) GetExtensionFactories() []string {
	var factories []string
	seen := make(map[string]bool)

	for interfaceName := range c.InterfacesWithExtensions {
		// Remove "Interface" suffix if present to get the base name
		baseName := interfaceName
		if strings.HasSuffix(baseName, "Interface") {
			baseName = strings.TrimSuffix(baseName, "Interface")
		}

		// Generate ExtensionFactory (for the Extension class)
		extFactory := baseName + "ExtensionFactory"
		if !seen[extFactory] {
			factories = append(factories, extFactory)
			seen[extFactory] = true
		}

		// Generate ExtensionInterfaceFactory (for the ExtensionInterface)
		extIfaceFactory := baseName + "ExtensionInterfaceFactory"
		if !seen[extIfaceFactory] {
			factories = append(factories, extIfaceFactory)
			seen[extIfaceFactory] = true
		}
	}

	return factories
}

// AddExtensibleDataInterfaces adds interfaces that extend ExtensibleDataInterface
// These also need Extension/ExtensionFactory classes generated
func (c *ExtensionAttributesConfig) AddExtensibleDataInterfaces(interfaceNames []string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, name := range interfaceNames {
		c.InterfacesWithExtensions[name] = true
	}
}

// GetExtensionClasses returns all interfaces that need Extension/ExtensionInterface classes generated
// Returns map of interfaceName -> attributes (may be empty for interfaces with no defined attributes)
func (c *ExtensionAttributesConfig) GetExtensionClasses() map[string][]ExtensionAttribute {
	result := make(map[string][]ExtensionAttribute)

	for interfaceName := range c.InterfacesWithExtensions {
		// Get attributes if any were defined, otherwise empty slice
		attrs, _ := c.Attributes[interfaceName]
		result[interfaceName] = attrs
	}

	return result
}
