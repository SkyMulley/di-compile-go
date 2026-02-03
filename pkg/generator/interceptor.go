package generator

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"magento-di-compile/pkg/parser"
)

// Generator handles code generation
type Generator struct {
	OutputDir   string
	MetadataDir string
	workers     int
	classes     map[string]*parser.ClassInfo
}

// Stats holds generation statistics
type Stats struct {
	Interceptors int64
	Proxies      int64
	Factories    int64
	Extensions   int64
	Errors       int64
}

// NewGenerator creates a new code generator
func NewGenerator(outputDir, metadataDir string, workers int) *Generator {
	return &Generator{
		OutputDir:   outputDir,
		MetadataDir: metadataDir,
		workers:     workers,
	}
}

// SetClasses sets the class map for inheritance lookup
func (g *Generator) SetClasses(classes map[string]*parser.ClassInfo) {
	g.classes = classes
}

// GenerateInterceptors generates all interceptor classes in parallel
func (g *Generator) GenerateInterceptors(intercepted map[string][]string, classes map[string]*parser.ClassInfo, stats *Stats) {
	g.classes = classes

	var wg sync.WaitGroup
	workChan := make(chan struct {
		className string
		methods   []string
	}, len(intercepted))

	// Queue work
	for className, methods := range intercepted {
		workChan <- struct {
			className string
			methods   []string
		}{className, methods}
	}
	close(workChan)

	// Start workers
	for i := 0; i < g.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for work := range workChan {
				classInfo, exists := classes[work.className]
				if !exists {
					atomic.AddInt64(&stats.Errors, 1)
					continue
				}

				if err := g.generateInterceptor(classInfo, work.methods); err != nil {
					atomic.AddInt64(&stats.Errors, 1)
				} else {
					atomic.AddInt64(&stats.Interceptors, 1)
				}
			}
		}()
	}

	wg.Wait()
}

// generateInterceptor generates a single interceptor class
func (g *Generator) generateInterceptor(classInfo *parser.ClassInfo, interceptedMethods []string) error {
	var sb strings.Builder

	// Header
	sb.WriteString("<?php\n")
	sb.WriteString(fmt.Sprintf("namespace %s;\n\n", classInfo.FullName))
	sb.WriteString(fmt.Sprintf("/**\n * Interceptor class for @see \\%s\n */\n", classInfo.FullName))
	sb.WriteString(fmt.Sprintf("class Interceptor extends \\%s implements \\Magento\\Framework\\Interception\\InterceptorInterface\n", classInfo.FullName))
	sb.WriteString("{\n")
	sb.WriteString("    use \\Magento\\Framework\\Interception\\Interceptor;\n\n")

	// Find constructor (might be inherited)
	constructorParams, constructorArgs := g.findConstructor(classInfo)

	// Constructor
	if constructorParams != "" {
		sb.WriteString(fmt.Sprintf("    public function __construct(%s)\n", constructorParams))
		sb.WriteString("    {\n")
		sb.WriteString("        $this->___init();\n")
		sb.WriteString(fmt.Sprintf("        parent::__construct(%s);\n", constructorArgs))
		sb.WriteString("    }\n")
	} else {
		sb.WriteString("    public function __construct()\n")
		sb.WriteString("    {\n")
		sb.WriteString("        $this->___init();\n")
		sb.WriteString("    }\n")
	}

	// Collect all interceptable methods (including inherited)
	allMethods := g.collectAllMethods(classInfo)

	// Generate method wrappers
	for _, method := range allMethods {
		// Check if this method is in the intercepted list
		isIntercepted := false
		for _, im := range interceptedMethods {
			if im == method.Name {
				isIntercepted = true
				break
			}
		}

		// Only generate if method is intercepted (or if we're generating all methods)
		if !isIntercepted && len(interceptedMethods) > 0 {
			continue
		}

		sb.WriteString("\n    /**\n     * {@inheritdoc}\n     */\n")

		// Method signature
		sig := fmt.Sprintf("    public function %s(%s)", method.Name, method.Params)
		if method.ReturnType != "" {
			sig += fmt.Sprintf(": %s", method.ReturnType)
		}
		sb.WriteString(sig + "\n")
		sb.WriteString("    {\n")

		// Method body
		sb.WriteString(fmt.Sprintf("        $pluginInfo = $this->pluginList->getNext($this->subjectType, '%s');\n", method.Name))

		if method.ReturnType == "void" {
			sb.WriteString(fmt.Sprintf("        $pluginInfo ? $this->___callPlugins('%s', func_get_args(), $pluginInfo) : parent::%s(", method.Name, method.Name))
		} else {
			sb.WriteString(fmt.Sprintf("        return $pluginInfo ? $this->___callPlugins('%s', func_get_args(), $pluginInfo) : parent::%s(", method.Name, method.Name))
		}

		// Pass arguments to parent
		args := parser.ExtractArgNames(method.Params)
		sb.WriteString(args)
		sb.WriteString(");\n")
		sb.WriteString("    }\n")
	}

	sb.WriteString("}\n")

	// Write file
	outputPath := filepath.Join(g.OutputDir, strings.ReplaceAll(classInfo.FullName, "\\", "/"), "Interceptor.php")
	return g.writeFile(outputPath, sb.String())
}

// findConstructor finds the constructor parameters by walking up the inheritance chain
func (g *Generator) findConstructor(classInfo *parser.ClassInfo) (params string, args string) {
	// Check current class first
	if classInfo.Constructor != nil && classInfo.Constructor.Params != "" {
		return classInfo.Constructor.Params, parser.ExtractArgNames(classInfo.Constructor.Params)
	}

	// Walk up the inheritance chain
	visited := make(map[string]bool)
	current := classInfo

	for {
		if current.Parent == "" {
			break
		}

		parent := normalizeClassName(current.Parent)
		if visited[parent] {
			break
		}
		visited[parent] = true

		parentInfo, exists := g.classes[parent]
		if !exists {
			break
		}

		if parentInfo.Constructor != nil && parentInfo.Constructor.Params != "" {
			return parentInfo.Constructor.Params, parser.ExtractArgNames(parentInfo.Constructor.Params)
		}

		current = parentInfo
	}

	return "", ""
}

// collectAllMethods collects all interceptable methods including inherited ones
func (g *Generator) collectAllMethods(classInfo *parser.ClassInfo) []parser.MethodInfo {
	methodMap := make(map[string]parser.MethodInfo)

	// Collect from inheritance chain (parent first, so child can override)
	var collectFromParents func(info *parser.ClassInfo, depth int)
	collectFromParents = func(info *parser.ClassInfo, depth int) {
		if depth > 20 || info == nil {
			return
		}

		// First collect from parent
		if info.Parent != "" {
			parent := normalizeClassName(info.Parent)
			if parentInfo, exists := g.classes[parent]; exists {
				if !parentInfo.IsInterface {
					collectFromParents(parentInfo, depth+1)
				}
			}
		}

		// Then add/override with current class methods
		for _, m := range info.GetInterceptableMethods() {
			methodMap[m.Name] = m
		}
	}

	collectFromParents(classInfo, 0)

	// Convert to slice
	var methods []parser.MethodInfo
	for _, m := range methodMap {
		methods = append(methods, m)
	}

	// Sort for consistent output
	sort.Slice(methods, func(i, j int) bool {
		return methods[i].Name < methods[j].Name
	})

	return methods
}

func normalizeClassName(name string) string {
	return strings.TrimPrefix(strings.TrimSpace(name), "\\")
}

// GenerateProxies generates all proxy classes in parallel
func (g *Generator) GenerateProxies(proxies []string, classes map[string]*parser.ClassInfo, stats *Stats) {
	g.classes = classes

	var wg sync.WaitGroup
	workChan := make(chan string, len(proxies))

	for _, proxy := range proxies {
		workChan <- proxy
	}
	close(workChan)

	for i := 0; i < g.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for proxyName := range workChan {
				// Extract base class name (remove \Proxy suffix)
				baseClass := strings.TrimSuffix(proxyName, "\\Proxy")

				classInfo, exists := classes[baseClass]
				if !exists {
					// Create minimal class info for unknown classes
					parts := strings.Split(baseClass, "\\")
					lastIdx := len(parts) - 1
					if lastIdx < 0 {
						lastIdx = 0
					}
					classInfo = &parser.ClassInfo{
						FullName:  baseClass,
						Namespace: strings.Join(parts[:lastIdx], "\\"),
						Name:      parts[lastIdx],
					}
				}

				if err := g.generateProxy(classInfo); err != nil {
					atomic.AddInt64(&stats.Errors, 1)
				} else {
					atomic.AddInt64(&stats.Proxies, 1)
				}
			}
		}()
	}

	wg.Wait()
}

// generateProxy generates a single proxy class
func (g *Generator) generateProxy(classInfo *parser.ClassInfo) error {
	var sb strings.Builder

	escapedName := strings.ReplaceAll(classInfo.FullName, "\\", "\\\\")

	sb.WriteString("<?php\n")
	sb.WriteString(fmt.Sprintf("namespace %s;\n\n", classInfo.FullName))
	sb.WriteString(fmt.Sprintf("/**\n * Proxy class for @see \\%s\n */\n", classInfo.FullName))
	sb.WriteString(fmt.Sprintf("class Proxy extends \\%s implements \\Magento\\Framework\\ObjectManager\\NoninterceptableInterface\n", classInfo.FullName))
	sb.WriteString("{\n")

	// Properties
	sb.WriteString("    /**\n     * Object Manager instance\n     *\n     * @var \\Magento\\Framework\\ObjectManagerInterface\n     */\n")
	sb.WriteString("    protected $_objectManager = null;\n\n")
	sb.WriteString("    /**\n     * Proxied instance name\n     *\n     * @var string\n     */\n")
	sb.WriteString("    protected $_instanceName = null;\n\n")
	sb.WriteString(fmt.Sprintf("    /**\n     * Proxied instance\n     *\n     * @var \\%s\n     */\n", classInfo.FullName))
	sb.WriteString("    protected $_subject = null;\n\n")
	sb.WriteString("    /**\n     * Instance shareability flag\n     *\n     * @var bool\n     */\n")
	sb.WriteString("    protected $_isShared = null;\n\n")

	// Constructor
	sb.WriteString("    /**\n     * Proxy constructor\n     *\n")
	sb.WriteString("     * @param \\Magento\\Framework\\ObjectManagerInterface $objectManager\n")
	sb.WriteString("     * @param string $instanceName\n")
	sb.WriteString("     * @param bool $shared\n     */\n")
	sb.WriteString(fmt.Sprintf("    public function __construct(\\Magento\\Framework\\ObjectManagerInterface $objectManager, $instanceName = '\\\\%s', $shared = true)\n", escapedName))
	sb.WriteString("    {\n")
	sb.WriteString("        $this->_objectManager = $objectManager;\n")
	sb.WriteString("        $this->_instanceName = $instanceName;\n")
	sb.WriteString("        $this->_isShared = $shared;\n")
	sb.WriteString("    }\n\n")

	// __sleep
	sb.WriteString("    /**\n     * @return array\n     */\n")
	sb.WriteString("    public function __sleep()\n")
	sb.WriteString("    {\n")
	sb.WriteString("        return ['_subject', '_isShared', '_instanceName'];\n")
	sb.WriteString("    }\n\n")

	// __wakeup
	sb.WriteString("    /**\n     * Retrieve ObjectManager from global scope\n     */\n")
	sb.WriteString("    public function __wakeup()\n")
	sb.WriteString("    {\n")
	sb.WriteString("        $this->_objectManager = \\Magento\\Framework\\App\\ObjectManager::getInstance();\n")
	sb.WriteString("    }\n\n")

	// __clone
	sb.WriteString("    /**\n     * Clone proxied instance\n     */\n")
	sb.WriteString("    public function __clone()\n")
	sb.WriteString("    {\n")
	sb.WriteString("        if ($this->_subject) {\n")
	sb.WriteString("            $this->_subject = clone $this->_getSubject();\n")
	sb.WriteString("        }\n")
	sb.WriteString("    }\n\n")

	// __debugInfo
	sb.WriteString("    /**\n     * Debug proxied instance\n     */\n")
	sb.WriteString("    public function __debugInfo()\n")
	sb.WriteString("    {\n")
	sb.WriteString("        return ['i' => $this->_subject];\n")
	sb.WriteString("    }\n\n")

	// _getSubject
	sb.WriteString(fmt.Sprintf("    /**\n     * Get proxied instance\n     *\n     * @return \\%s\n     */\n", classInfo.FullName))
	sb.WriteString("    protected function _getSubject()\n")
	sb.WriteString("    {\n")
	sb.WriteString("        if (!$this->_subject) {\n")
	sb.WriteString("            $this->_subject = true === $this->_isShared\n")
	sb.WriteString("                ? $this->_objectManager->get($this->_instanceName)\n")
	sb.WriteString("                : $this->_objectManager->create($this->_instanceName);\n")
	sb.WriteString("        }\n")
	sb.WriteString("        return $this->_subject;\n")
	sb.WriteString("    }\n")

	// Collect all methods (including inherited)
	allMethods := g.collectAllMethods(classInfo)

	// Proxy methods
	for _, method := range allMethods {
		sb.WriteString("\n    /**\n     * {@inheritdoc}\n     */\n")
		sig := fmt.Sprintf("    public function %s(%s)", method.Name, method.Params)
		if method.ReturnType != "" {
			sig += fmt.Sprintf(": %s", method.ReturnType)
		}
		sb.WriteString(sig + "\n")
		sb.WriteString("    {\n")

		args := parser.ExtractArgNames(method.Params)
		if method.ReturnType == "void" {
			sb.WriteString(fmt.Sprintf("        $this->_getSubject()->%s(%s);\n", method.Name, args))
		} else {
			sb.WriteString(fmt.Sprintf("        return $this->_getSubject()->%s(%s);\n", method.Name, args))
		}
		sb.WriteString("    }\n")
	}

	// _resetState method for long-running processes (queue workers, etc.)
	sb.WriteString("\n    /**\n     * Reset state of proxied instance\n     */\n")
	sb.WriteString("    public function _resetState(): void\n")
	sb.WriteString("    {\n")
	sb.WriteString("        if ($this->_subject) {\n")
	sb.WriteString("            $this->_subject->_resetState();\n")
	sb.WriteString("        }\n")
	sb.WriteString("    }\n")

	sb.WriteString("}\n")

	outputPath := filepath.Join(g.OutputDir, strings.ReplaceAll(classInfo.FullName, "\\", "/"), "Proxy.php")
	return g.writeFile(outputPath, sb.String())
}

// GenerateFactories generates all factory classes in parallel
func (g *Generator) GenerateFactories(factories []string, stats *Stats) {
	var wg sync.WaitGroup
	workChan := make(chan string, len(factories))

	for _, factory := range factories {
		workChan <- factory
	}
	close(workChan)

	for i := 0; i < g.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for factoryName := range workChan {
				if err := g.generateFactory(factoryName); err != nil {
					atomic.AddInt64(&stats.Errors, 1)
				} else {
					atomic.AddInt64(&stats.Factories, 1)
				}
			}
		}()
	}

	wg.Wait()
}

// generateFactory generates a single factory class
func (g *Generator) generateFactory(factoryName string) error {
	// Extract base class name (remove Factory suffix)
	baseClass := strings.TrimSuffix(factoryName, "Factory")

	// Get namespace and class name
	lastSlash := strings.LastIndex(baseClass, "\\")
	var namespace, className string
	if lastSlash >= 0 {
		namespace = baseClass[:lastSlash]
		className = baseClass[lastSlash+1:]
	} else {
		className = baseClass
	}

	escapedName := strings.ReplaceAll(baseClass, "\\", "\\\\")

	var sb strings.Builder

	sb.WriteString("<?php\n")
	if namespace != "" {
		sb.WriteString(fmt.Sprintf("namespace %s;\n\n", namespace))
	}
	sb.WriteString(fmt.Sprintf("/**\n * Factory class for @see \\%s\n */\n", baseClass))
	sb.WriteString(fmt.Sprintf("class %sFactory\n", className))
	sb.WriteString("{\n")

	// Properties
	sb.WriteString("    /**\n     * Object Manager instance\n     *\n     * @var \\Magento\\Framework\\ObjectManagerInterface\n     */\n")
	sb.WriteString("    protected $_objectManager = null;\n\n")
	sb.WriteString("    /**\n     * Instance name to create\n     *\n     * @var string\n     */\n")
	sb.WriteString("    protected $_instanceName = null;\n\n")

	// Constructor
	sb.WriteString("    /**\n     * Factory constructor\n     *\n")
	sb.WriteString("     * @param \\Magento\\Framework\\ObjectManagerInterface $objectManager\n")
	sb.WriteString("     * @param string $instanceName\n     */\n")
	sb.WriteString(fmt.Sprintf("    public function __construct(\\Magento\\Framework\\ObjectManagerInterface $objectManager, $instanceName = '\\\\%s')\n", escapedName))
	sb.WriteString("    {\n")
	sb.WriteString("        $this->_objectManager = $objectManager;\n")
	sb.WriteString("        $this->_instanceName = $instanceName;\n")
	sb.WriteString("    }\n\n")

	// create method
	sb.WriteString(fmt.Sprintf("    /**\n     * Create class instance with specified parameters\n     *\n     * @param array $data\n     * @return \\%s\n     */\n", baseClass))
	sb.WriteString("    public function create(array $data = [])\n")
	sb.WriteString("    {\n")
	sb.WriteString("        return $this->_objectManager->create($this->_instanceName, $data);\n")
	sb.WriteString("    }\n")

	sb.WriteString("}\n")

	outputPath := filepath.Join(g.OutputDir, strings.ReplaceAll(factoryName, "\\", "/")+".php")
	return g.writeFile(outputPath, sb.String())
}

// GenerateInterceptionMetadata generates the interception.php metadata file
func (g *Generator) GenerateInterceptionMetadata(intercepted map[string][]string, classes map[string]*parser.ClassInfo) error {
	// Build sorted list of all classes with interception status
	interceptionMap := make(map[string]bool)

	// Add all intercepted classes
	for className := range intercepted {
		interceptionMap[className] = true
	}

	// Add non-intercepted classes as false
	for className := range classes {
		if _, exists := interceptionMap[className]; !exists {
			interceptionMap[className] = false
		}
	}

	// Sort keys for reproducible output
	var keys []string
	for k := range interceptionMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var sb strings.Builder
	sb.WriteString("<?php return array (\n")

	for _, className := range keys {
		hasInterceptor := interceptionMap[className]
		if hasInterceptor {
			sb.WriteString(fmt.Sprintf("  '%s' => true,\n", className))
		} else {
			sb.WriteString(fmt.Sprintf("  '%s' => false,\n", className))
		}
	}

	sb.WriteString(");\n")

	outputPath := filepath.Join(g.MetadataDir, "interception.php")
	return g.writeFile(outputPath, sb.String())
}

// GeneratePluginListMetadata generates the plugin-list.php metadata files for each scope
func (g *Generator) GeneratePluginListMetadata(plugins map[string][]PluginInfo) error {
	// Generate global plugin list
	scopes := []string{"global", "frontend", "adminhtml", "webapi_rest", "webapi_soap", "graphql", "crontab"}

	for _, scope := range scopes {
		filename := fmt.Sprintf("primary|global|%s|plugin-list.php", scope)
		if scope == "global" {
			filename = "primary|global|plugin-list.php"
		}

		var sb strings.Builder
		sb.WriteString("<?php return array (\n")

		// Sort plugin keys for reproducible output
		var keys []string
		for k := range plugins {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		for _, className := range keys {
			pluginList := plugins[className]
			if len(pluginList) == 0 {
				continue
			}

			sb.WriteString(fmt.Sprintf("  '%s' => \n", className))
			sb.WriteString("  array (\n")

			for _, plugin := range pluginList {
				sb.WriteString(fmt.Sprintf("    '%s' => \n", plugin.Name))
				sb.WriteString("    array (\n")
				sb.WriteString(fmt.Sprintf("      'sortOrder' => %d,\n", plugin.SortOrder))
				sb.WriteString(fmt.Sprintf("      'instance' => '%s',\n", plugin.Type))
				sb.WriteString("    ),\n")
			}

			sb.WriteString("  ),\n")
		}

		sb.WriteString(");\n")

		outputPath := filepath.Join(g.MetadataDir, filename)
		if err := g.writeFile(outputPath, sb.String()); err != nil {
			return err
		}
	}

	return nil
}

// PluginInfo represents plugin information for metadata
type PluginInfo struct {
	Name      string
	Type      string
	SortOrder int
}

// writeFile writes content to a file, creating directories as needed
func (g *Generator) writeFile(path string, content string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0644)
}

// PrintSummary prints a summary of generated files
func (s *Stats) PrintSummary() {
	fmt.Printf("\nGeneration Summary:\n")
	fmt.Printf("  Interceptors generated: %d\n", s.Interceptors)
	fmt.Printf("  Proxies generated:      %d\n", s.Proxies)
	fmt.Printf("  Factories generated:    %d\n", s.Factories)
	fmt.Printf("  Extensions generated:   %d\n", s.Extensions)
	if s.Errors > 0 {
		fmt.Printf("  Errors:                 %d\n", s.Errors)
	}
}

// ExtensionAttribute represents an extension attribute for code generation
type ExtensionAttribute struct {
	Code string
	Type string
}

// GenerateExtensions generates Extension and ExtensionInterface classes for extensible interfaces
func (g *Generator) GenerateExtensions(extensions map[string][]ExtensionAttribute, stats *Stats) {
	var wg sync.WaitGroup
	workChan := make(chan struct {
		interfaceName string
		attributes    []ExtensionAttribute
	}, len(extensions))

	for iface, attrs := range extensions {
		workChan <- struct {
			interfaceName string
			attributes    []ExtensionAttribute
		}{iface, attrs}
	}
	close(workChan)

	for i := 0; i < g.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for work := range workChan {
				// Generate ExtensionInterface
				if err := g.generateExtensionInterface(work.interfaceName, work.attributes); err != nil {
					atomic.AddInt64(&stats.Errors, 1)
				} else {
					atomic.AddInt64(&stats.Extensions, 1)
				}

				// Generate Extension class
				if err := g.generateExtension(work.interfaceName, work.attributes); err != nil {
					atomic.AddInt64(&stats.Errors, 1)
				} else {
					atomic.AddInt64(&stats.Extensions, 1)
				}
			}
		}()
	}

	wg.Wait()
}

// generateExtensionInterface generates an ExtensionInterface for an extensible interface
func (g *Generator) generateExtensionInterface(interfaceName string, attributes []ExtensionAttribute) error {
	// Get base name by removing "Interface" suffix
	baseName := interfaceName
	if strings.HasSuffix(baseName, "Interface") {
		baseName = strings.TrimSuffix(baseName, "Interface")
	}

	// Get namespace and class name
	lastSlash := strings.LastIndex(baseName, "\\")
	var namespace, className string
	if lastSlash >= 0 {
		namespace = baseName[:lastSlash]
		className = baseName[lastSlash+1:]
	} else {
		className = baseName
	}

	var sb strings.Builder

	sb.WriteString("<?php\n")
	if namespace != "" {
		sb.WriteString(fmt.Sprintf("namespace %s;\n\n", namespace))
	}
	sb.WriteString(fmt.Sprintf("/**\n * ExtensionInterface class for @see \\%s\n */\n", interfaceName))
	sb.WriteString(fmt.Sprintf("interface %sExtensionInterface extends \\Magento\\Framework\\Api\\ExtensionAttributesInterface\n", className))
	sb.WriteString("{\n")

	// Generate getter/setter method signatures for each attribute
	for _, attr := range attributes {
		methodName := toPascalCase(attr.Code)
		phpType := convertToPhpType(attr.Type)
		returnType := phpType
		if !strings.HasSuffix(returnType, "[]") {
			returnType += "|null"
		}

		// Getter
		sb.WriteString(fmt.Sprintf("    /**\n     * @return %s\n     */\n", returnType))
		sb.WriteString(fmt.Sprintf("    public function get%s();\n\n", methodName))

		// Setter
		sb.WriteString(fmt.Sprintf("    /**\n     * @param %s $%s\n     * @return $this\n     */\n", phpType, attr.Code))
		sb.WriteString(fmt.Sprintf("    public function set%s($%s);\n\n", methodName, attr.Code))
	}

	sb.WriteString("}\n")

	outputPath := filepath.Join(g.OutputDir, strings.ReplaceAll(baseName, "\\", "/")+"ExtensionInterface.php")
	return g.writeFile(outputPath, sb.String())
}

// generateExtension generates an Extension class for an extensible interface
func (g *Generator) generateExtension(interfaceName string, attributes []ExtensionAttribute) error {
	// Get base name by removing "Interface" suffix
	baseName := interfaceName
	if strings.HasSuffix(baseName, "Interface") {
		baseName = strings.TrimSuffix(baseName, "Interface")
	}

	// Get namespace and class name
	lastSlash := strings.LastIndex(baseName, "\\")
	var namespace, className string
	if lastSlash >= 0 {
		namespace = baseName[:lastSlash]
		className = baseName[lastSlash+1:]
	} else {
		className = baseName
	}

	var sb strings.Builder

	sb.WriteString("<?php\n")
	if namespace != "" {
		sb.WriteString(fmt.Sprintf("namespace %s;\n\n", namespace))
	}
	sb.WriteString(fmt.Sprintf("/**\n * Extension class for @see \\%s\n */\n", interfaceName))
	sb.WriteString(fmt.Sprintf("class %sExtension extends \\Magento\\Framework\\Api\\AbstractSimpleObject implements %sExtensionInterface\n", className, className))
	sb.WriteString("{\n")

	// Generate getter/setter methods for each attribute
	for _, attr := range attributes {
		methodName := toPascalCase(attr.Code)
		phpType := convertToPhpType(attr.Type)
		returnType := phpType
		if !strings.HasSuffix(returnType, "[]") {
			returnType += "|null"
		}

		// Getter
		sb.WriteString(fmt.Sprintf("    /**\n     * @return %s\n     */\n", returnType))
		sb.WriteString(fmt.Sprintf("    public function get%s()\n", methodName))
		sb.WriteString("    {\n")
		sb.WriteString(fmt.Sprintf("        return $this->_get('%s');\n", attr.Code))
		sb.WriteString("    }\n\n")

		// Setter
		sb.WriteString(fmt.Sprintf("    /**\n     * @param %s $%s\n     * @return $this\n     */\n", phpType, attr.Code))
		sb.WriteString(fmt.Sprintf("    public function set%s($%s)\n", methodName, attr.Code))
		sb.WriteString("    {\n")
		sb.WriteString(fmt.Sprintf("        $this->setData('%s', $%s);\n", attr.Code, attr.Code))
		sb.WriteString("        return $this;\n")
		sb.WriteString("    }\n\n")
	}

	sb.WriteString("}\n")

	outputPath := filepath.Join(g.OutputDir, strings.ReplaceAll(baseName, "\\", "/")+"Extension.php")
	return g.writeFile(outputPath, sb.String())
}

// toPascalCase converts snake_case to PascalCase
func toPascalCase(s string) string {
	parts := strings.Split(s, "_")
	for i, part := range parts {
		if len(part) > 0 {
			parts[i] = strings.ToUpper(part[:1]) + part[1:]
		}
	}
	return strings.Join(parts, "")
}

// convertToPhpType converts extension attribute type to PHP docblock type
func convertToPhpType(attrType string) string {
	// Handle array types
	if strings.HasSuffix(attrType, "[]") {
		baseType := strings.TrimSuffix(attrType, "[]")
		return convertToPhpType(baseType) + "[]"
	}

	// Normalize and ensure leading backslash for class types
	if strings.Contains(attrType, "\\") {
		return "\\" + strings.TrimPrefix(attrType, "\\")
	}

	// Map primitive types
	switch attrType {
	case "int", "integer":
		return "int"
	case "float", "double":
		return "float"
	case "string":
		return "string"
	case "bool", "boolean":
		return "bool"
	case "array":
		return "array"
	case "mixed":
		return "mixed"
	default:
		// Assume it's a class type
		if attrType != "" && !strings.HasPrefix(attrType, "\\") {
			return "\\" + attrType
		}
		return attrType
	}
}
