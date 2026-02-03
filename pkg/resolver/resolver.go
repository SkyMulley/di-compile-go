package resolver

import (
	"regexp"
	"strings"

	"magento-di-compile/pkg/config"
	"magento-di-compile/pkg/parser"
)

// InterceptedClass represents a class that needs an interceptor
type InterceptedClass struct {
	ClassName string
	Methods   []string
	ClassInfo *parser.ClassInfo
}

var (
	// Regex patterns for checking if a single type name is a Proxy/Factory (for di.xml types)
	proxyTypeRe   = regexp.MustCompile(`\\Proxy$`)
	factoryTypeRe = regexp.MustCompile(`Factory$`)

	// Regex to match Proxy/Factory class names in parameter strings
	// Matches: \Namespace\ClassProxy or ?Namespace\ClassProxy or ClassProxy (when preceded by space/start)
	// Does NOT match variable names like $proxyVar
	proxyParamRe   = regexp.MustCompile(`(?:^|[^A-Za-z0-9_$])([\\]?[A-Za-z][A-Za-z0-9_\\]*\\Proxy)(?:\s|$|,)`)
	factoryParamRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9_$])([\\]?[A-Za-z][A-Za-z0-9_\\]*Factory)(?:\s|$|,)`)
)

// ResolveInterceptedClasses determines which classes need interceptors
// This now properly handles:
// 1. Direct plugins on classes
// 2. Plugins on interfaces - finds all implementing classes
// 3. Plugins resolved through preference chain
// 4. Only includes methods that actually have plugins defined (matches PHP behavior)
func ResolveInterceptedClasses(classes map[string]*parser.ClassInfo, diConfig *config.DiConfig) map[string][]string {
	intercepted := make(map[string][]string)

	// Build reverse lookup: interface/parent -> implementing classes
	implementers := buildImplementersMap(classes)

	// Build a map of pluginTarget -> plugged methods by scanning plugin classes
	pluggedMethods := buildPluggedMethodsMap(diConfig, classes)

	// Process each plugin definition
	for pluginTarget := range diConfig.Plugins {
		// Find all classes that should be intercepted for this plugin target
		targetClasses := findInterceptedClasses(pluginTarget, classes, diConfig, implementers)

		// Get methods that are actually plugged for this target
		methodsForTarget := pluggedMethods[normalizeClassName(pluginTarget)]

		for _, className := range targetClasses {
			classInfo, exists := classes[className]
			if !exists {
				// Try without leading backslash
				className = strings.TrimPrefix(className, "\\")
				classInfo, exists = classes[className]
			}

			if !exists {
				// Class not found - still mark for interception (may be autoloaded)
				if _, alreadyExists := intercepted[className]; !alreadyExists {
					intercepted[className] = methodsForTarget
				} else {
					// Merge methods
					intercepted[className] = mergeMethodLists(intercepted[className], methodsForTarget)
				}
				continue
			}

			// Check if class can be intercepted
			if !classInfo.CanBeIntercepted() {
				continue
			}

			// Only intercept Magento-related classes
			// Skip vendor classes that aren't Magento modules
			if !isMagentoClass(classInfo) {
				continue
			}

			// Merge with any existing methods (from other plugin targets)
			if existingMethods, alreadyExists := intercepted[className]; alreadyExists {
				intercepted[className] = mergeMethodLists(existingMethods, methodsForTarget)
			} else {
				intercepted[className] = methodsForTarget
			}
		}
	}

	return intercepted
}

// buildPluggedMethodsMap scans all plugin classes to find which methods they intercept
// Returns a map of pluginTarget -> list of method names that have plugins
func buildPluggedMethodsMap(diConfig *config.DiConfig, classes map[string]*parser.ClassInfo) map[string][]string {
	result := make(map[string][]string)

	for pluginTarget, plugins := range diConfig.Plugins {
		target := normalizeClassName(pluginTarget)
		methodSet := make(map[string]bool)

		for _, plugin := range plugins {
			pluginClass := normalizeClassName(plugin.Type)
			pluginInfo, exists := classes[pluginClass]
			if !exists {
				continue
			}

			// Scan plugin class methods for before*, after*, around* patterns
			for _, method := range pluginInfo.Methods {
				baseName := extractPluginMethodBase(method.Name)
				if baseName != "" {
					methodSet[baseName] = true
				}
			}
		}

		// Convert set to list
		var methods []string
		for m := range methodSet {
			methods = append(methods, m)
		}
		result[target] = methods
	}

	return result
}

// extractPluginMethodBase extracts the base method name from a plugin method
// e.g., "beforeSave" -> "save", "afterLoad" -> "load", "aroundExecute" -> "execute"
func extractPluginMethodBase(methodName string) string {
	prefixes := []string{"before", "after", "around"}
	for _, prefix := range prefixes {
		if strings.HasPrefix(methodName, prefix) && len(methodName) > len(prefix) {
			// Get the part after the prefix and lowercase the first character
			base := methodName[len(prefix):]
			if len(base) > 0 {
				// Convert first character to lowercase (beforeSave -> Save -> save)
				return strings.ToLower(base[:1]) + base[1:]
			}
		}
	}
	return ""
}

// mergeMethodLists merges two method lists, removing duplicates
func mergeMethodLists(a, b []string) []string {
	seen := make(map[string]bool)
	for _, m := range a {
		seen[m] = true
	}
	for _, m := range b {
		seen[m] = true
	}

	var result []string
	for m := range seen {
		result = append(result, m)
	}
	return result
}

// buildImplementersMap creates a reverse lookup from interface/parent to implementing classes
// It now also tracks interface inheritance so that a class implementing ChildInterface
// is also found when looking for implementers of ParentInterface
func buildImplementersMap(classes map[string]*parser.ClassInfo) map[string][]string {
	implementers := make(map[string][]string)

	// First, build interface inheritance map (interface -> parent interfaces)
	interfaceParents := make(map[string][]string)
	for name, info := range classes {
		if info.IsInterface {
			// For interfaces, Parent contains the extended interface (e.g., interface Foo extends Bar)
			if info.Parent != "" {
				parent := normalizeClassName(info.Parent)
				interfaceParents[name] = append(interfaceParents[name], parent)
			}
			// Also check Interfaces field for multiple inheritance
			for _, parent := range info.Interfaces {
				parent = normalizeClassName(parent)
				interfaceParents[name] = append(interfaceParents[name], parent)
			}
		}
	}

	// Helper to get all ancestor interfaces (transitive closure)
	var getAllAncestorInterfaces func(iface string, visited map[string]bool) []string
	getAllAncestorInterfaces = func(iface string, visited map[string]bool) []string {
		if visited[iface] {
			return nil
		}
		visited[iface] = true

		var ancestors []string
		if parents, ok := interfaceParents[iface]; ok {
			for _, parent := range parents {
				ancestors = append(ancestors, parent)
				ancestors = append(ancestors, getAllAncestorInterfaces(parent, visited)...)
			}
		}
		return ancestors
	}

	for className, classInfo := range classes {
		// Skip interfaces and traits - they can't be intercepted
		if classInfo.IsInterface || classInfo.IsTrait {
			continue
		}

		// Map parent class
		if classInfo.Parent != "" {
			parent := normalizeClassName(classInfo.Parent)
			implementers[parent] = append(implementers[parent], className)
		}

		// Map implemented interfaces AND all their ancestor interfaces
		allInterfaces := make(map[string]bool)
		for _, iface := range classInfo.Interfaces {
			iface = normalizeClassName(iface)
			allInterfaces[iface] = true
			// Add all ancestor interfaces
			visited := make(map[string]bool)
			for _, ancestor := range getAllAncestorInterfaces(iface, visited) {
				allInterfaces[ancestor] = true
			}
		}

		// Also check parent class's interfaces
		current := classInfo
		visitedClasses := make(map[string]bool)
		for current != nil && current.Parent != "" {
			parent := normalizeClassName(current.Parent)
			if visitedClasses[parent] {
				break
			}
			visitedClasses[parent] = true

			if parentInfo, exists := classes[parent]; exists {
				for _, iface := range parentInfo.Interfaces {
					iface = normalizeClassName(iface)
					allInterfaces[iface] = true
					visited := make(map[string]bool)
					for _, ancestor := range getAllAncestorInterfaces(iface, visited) {
						allInterfaces[ancestor] = true
					}
				}
				current = parentInfo
			} else {
				break
			}
		}

		// Add this class as an implementer of all interfaces it transitively implements
		for iface := range allInterfaces {
			implementers[iface] = append(implementers[iface], className)
		}
	}

	return implementers
}

// findInterceptedClasses finds all classes that should be intercepted for a given plugin target
// Matches PHP behavior by:
// 1. If target is a concrete class, intercept it AND all its children
// 2. If target is an interface, find ALL implementing classes (via implementers map)
// 3. If target is abstract, find all concrete descendants
func findInterceptedClasses(pluginTarget string, classes map[string]*parser.ClassInfo, diConfig *config.DiConfig, implementers map[string][]string) []string {
	var result []string
	visited := make(map[string]bool)
	added := make(map[string]bool)

	// Helper to add all concrete descendants of a class/interface
	var addDescendants func(className string, depth int)
	addDescendants = func(className string, depth int) {
		if depth > 50 || visited[className] {
			return
		}
		visited[className] = true

		classInfo, exists := classes[className]

		// Even if class doesn't exist in our map, check implementers
		// (handles interfaces that we know about from plugin config)
		if impls, ok := implementers[className]; ok {
			for _, impl := range impls {
				addDescendants(impl, depth+1)
			}
		}

		if !exists {
			return
		}

		// Add this class if it's concrete (not interface, not trait, not final)
		if !classInfo.IsInterface && !classInfo.IsTrait && !classInfo.IsFinal && !added[className] {
			result = append(result, className)
			added[className] = true
		}
	}

	target := normalizeClassName(pluginTarget)

	classInfo, exists := classes[target]

	// If it's an interface, find all implementing classes
	if !exists || classInfo.IsInterface {
		// Find all implementing classes through the implementers map
		addDescendants(target, 0)
		return result
	}

	// For concrete or abstract classes, add all descendants
	addDescendants(target, 0)
	return result
}

// getAllInterceptableMethods returns all interceptable methods including inherited ones
func getAllInterceptableMethods(classInfo *parser.ClassInfo, classes map[string]*parser.ClassInfo, hierarchy map[string][]string) []string {
	methodSet := make(map[string]bool)

	// Add methods from current class
	for _, m := range classInfo.GetInterceptableMethods() {
		methodSet[m.Name] = true
	}

	// Add inherited methods from parent classes
	var collectParentMethods func(className string, depth int)
	collectParentMethods = func(className string, depth int) {
		// Prevent infinite recursion
		if depth > 20 {
			return
		}

		parents, ok := hierarchy[className]
		if !ok {
			return
		}

		for _, parent := range parents {
			parent = normalizeClassName(parent)
			if parentInfo, exists := classes[parent]; exists {
				// Only add methods from parent classes (not interfaces)
				if !parentInfo.IsInterface {
					for _, m := range parentInfo.GetInterceptableMethods() {
						methodSet[m.Name] = true
					}
				}
				collectParentMethods(parent, depth+1)
			}
		}
	}

	collectParentMethods(classInfo.FullName, 0)

	// Convert to slice
	var methods []string
	for m := range methodSet {
		methods = append(methods, m)
	}

	return methods
}

// resolvePreference resolves an interface/class to its actual implementation
func resolvePreference(className string, diConfig *config.DiConfig) string {
	// Follow the preference chain
	visited := make(map[string]bool)
	current := className

	for {
		if visited[current] {
			// Circular reference, break
			break
		}
		visited[current] = true

		if impl, ok := diConfig.Preferences[current]; ok {
			current = impl
		} else {
			break
		}
	}

	return current
}

// normalizeClassName normalizes a class name by removing leading backslash
func normalizeClassName(name string) string {
	return strings.TrimPrefix(strings.TrimSpace(name), "\\")
}

// isMagentoClass checks if a class should be intercepted based on its file path
// Only intercepts classes from Magento modules, app/code, or generated/code
func isMagentoClass(classInfo *parser.ClassInfo) bool {
	path := classInfo.FilePath
	ns := classInfo.Namespace

	// Exclude test frameworks and development tools (regardless of path)
	excludedNamespaces := []string{
		"Magento\\FunctionalTestingFramework\\",
		"Magento\\TestFramework\\",
		"Magento\\ComposerRootUpdatePlugin\\",
		"Jose\\",
		"Composer\\",
		"Codeception\\",
		"PHPUnit\\",
		"Symfony\\",
		"Doctrine\\",
		"GuzzleHttp\\",
		"Monolog\\",
		"Psr\\",
		"Laminas\\",
		"Zend\\",
		"League\\",
		"phpseclib\\",
		"Brick\\",
		"Carbon\\",
		"Firebase\\",
		"Google\\",
		"Aws\\",
	}
	for _, prefix := range excludedNamespaces {
		if strings.HasPrefix(ns, prefix) {
			return false
		}
	}

	// Allow all app/code classes (custom modules)
	if strings.Contains(path, "/app/code/") {
		return true
	}

	// Allow generated code
	if strings.Contains(path, "/generated/code/") {
		return true
	}

	// Allow vendor/magento modules (excluding test tools already handled above)
	if strings.Contains(path, "/vendor/magento/") {
		return true
	}

	// Allow other vendor packages (third-party Magento modules like Hyva)
	if strings.Contains(path, "/vendor/") {
		return true
	}

	// Allow packages directory (commonly used for symlinked local packages)
	if strings.Contains(path, "/packages/") {
		return true
	}

	return false
}

// ResolveProxiesAndFactories identifies all proxy and factory classes needed
// Now also scans constructor parameters for Factory type hints
// Also includes extension attribute factories when extAttrConfig is provided
func ResolveProxiesAndFactories(diConfig *config.DiConfig, classes map[string]*parser.ClassInfo, extAttrConfig *config.ExtensionAttributesConfig) ([]string, []string) {
	proxies := make(map[string]bool)
	factories := make(map[string]bool)

	// Scan all type references for proxy/factory patterns from di.xml
	for typeName := range diConfig.Types {
		if proxyTypeRe.MatchString(typeName) {
			proxies[typeName] = true
		}
		if factoryTypeRe.MatchString(typeName) {
			factories[typeName] = true
		}
	}

	// Also check virtual type bases
	for _, vt := range diConfig.VirtualTypes {
		if proxyTypeRe.MatchString(vt.Type) {
			proxies[vt.Type] = true
		}
		if factoryTypeRe.MatchString(vt.Type) {
			factories[vt.Type] = true
		}
	}

	// Helper to scan parameter strings for Factory/Proxy references
	scanParams := func(params string) {
		// FindAllStringSubmatch returns all matches with capture groups
		factoryMatches := factoryParamRe.FindAllStringSubmatch(params, -1)
		for _, match := range factoryMatches {
			if len(match) > 1 {
				factoryName := normalizeClassName(match[1])
				if factoryName != "" {
					factories[factoryName] = true
				}
			}
		}
		proxyMatches := proxyParamRe.FindAllStringSubmatch(params, -1)
		for _, match := range proxyMatches {
			if len(match) > 1 {
				proxyName := normalizeClassName(match[1])
				if proxyName != "" {
					proxies[proxyName] = true
				}
			}
		}
	}

	// Scan all class constructors AND method parameters for Factory and Proxy type hints
	for _, classInfo := range classes {
		// Scan constructor
		if classInfo.Constructor != nil && classInfo.Constructor.Params != "" {
			scanParams(classInfo.Constructor.Params)
		}

		// Scan all method parameters
		for _, method := range classInfo.Methods {
			if method.Params != "" {
				scanParams(method.Params)
			}
		}
	}

	// Note: We don't generate InterfaceFactory for ALL interfaces - only those
	// that are actually referenced as constructor/method parameters.
	// PHP does generate more factories but they're based on runtime analysis.

	// Add built-in PHP class factories that are commonly used in Magento
	for _, builtIn := range config.BuiltInFactories {
		factories[builtIn+"Factory"] = true
	}

	// Add extension attribute factories if configuration is provided
	if extAttrConfig != nil {
		for _, extFactory := range extAttrConfig.GetExtensionFactories() {
			factories[extFactory] = true
		}
	}

	// Convert to slices
	var proxyList []string
	for p := range proxies {
		proxyList = append(proxyList, p)
	}

	var factoryList []string
	for f := range factories {
		factoryList = append(factoryList, f)
	}

	return proxyList, factoryList
}

// BuildClassHierarchy builds a map of class inheritance relationships
func BuildClassHierarchy(classes map[string]*parser.ClassInfo) map[string][]string {
	// child -> parents (including interfaces)
	hierarchy := make(map[string][]string)

	for name, info := range classes {
		var parents []string

		if info.Parent != "" {
			parents = append(parents, normalizeClassName(info.Parent))
		}
		for _, iface := range info.Interfaces {
			parents = append(parents, normalizeClassName(iface))
		}
		for _, trait := range info.Traits {
			parents = append(parents, normalizeClassName(trait))
		}

		if len(parents) > 0 {
			hierarchy[name] = parents
		}
	}

	return hierarchy
}

// GetAllParents returns all parent classes/interfaces for a given class
func GetAllParents(className string, hierarchy map[string][]string, classes map[string]*parser.ClassInfo) []string {
	visited := make(map[string]bool)
	var result []string

	var traverse func(name string)
	traverse = func(name string) {
		if visited[name] {
			return
		}
		visited[name] = true

		parents, ok := hierarchy[name]
		if !ok {
			return
		}

		for _, parent := range parents {
			result = append(result, parent)
			traverse(parent)
		}
	}

	traverse(className)
	return result
}

// Base interfaces that should not have Extension classes generated
var excludedExtensionInterfaces = map[string]bool{
	"Magento\\Framework\\Api\\ExtensibleDataInterface":       true,
	"Magento\\Framework\\Api\\CustomAttributesDataInterface": true,
	"Magento\\Framework\\Api\\ExtensionAttributesInterface":  true,
}

// FindExtensibleDataInterfaces finds all interfaces that extend ExtensibleDataInterface
// These interfaces need Extension/ExtensionFactory classes generated
func FindExtensibleDataInterfaces(classes map[string]*parser.ClassInfo) []string {
	var result []string
	seen := make(map[string]bool)

	// Build a map of interface inheritance for transitive lookup
	interfaceParents := make(map[string][]string)
	for name, info := range classes {
		if info.IsInterface {
			var parents []string
			if info.Parent != "" {
				parents = append(parents, normalizeClassName(info.Parent))
			}
			for _, iface := range info.Interfaces {
				parents = append(parents, normalizeClassName(iface))
			}
			if len(parents) > 0 {
				interfaceParents[name] = parents
			}
		}
	}

	// Check if an interface extends ExtensibleDataInterface (directly or transitively)
	var extendsExtensible func(name string, visited map[string]bool) bool
	extendsExtensible = func(name string, visited map[string]bool) bool {
		if visited[name] {
			return false
		}
		visited[name] = true

		// Check for the target interface (both with and without leading backslash)
		normalized := normalizeClassName(name)
		if normalized == "Magento\\Framework\\Api\\ExtensibleDataInterface" ||
			normalized == "Magento\\Framework\\Api\\CustomAttributesDataInterface" {
			return true
		}

		// Check parents
		if parents, ok := interfaceParents[normalized]; ok {
			for _, parent := range parents {
				if extendsExtensible(parent, visited) {
					return true
				}
			}
		}

		return false
	}

	// Find all interfaces that extend ExtensibleDataInterface
	for name, info := range classes {
		if !info.IsInterface {
			continue
		}

		// Skip base interfaces that shouldn't have extensions generated
		if excludedExtensionInterfaces[name] {
			continue
		}

		visited := make(map[string]bool)
		if extendsExtensible(name, visited) && !seen[name] {
			result = append(result, name)
			seen[name] = true
		}
	}

	return result
}

// ResolveVirtualTypes resolves virtual types to their actual implementation classes
func ResolveVirtualTypes(diConfig *config.DiConfig) map[string]string {
	resolved := make(map[string]string)

	for vtName, vt := range diConfig.VirtualTypes {
		// Follow the chain of virtual types
		actualType := vt.Type
		visited := make(map[string]bool)

		for {
			if visited[actualType] {
				break
			}
			visited[actualType] = true

			if nextVt, ok := diConfig.VirtualTypes[actualType]; ok {
				actualType = nextVt.Type
			} else {
				break
			}
		}

		resolved[vtName] = actualType
	}

	return resolved
}
