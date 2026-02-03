package parser

import (
	"bufio"
	"os"
	"regexp"
	"strings"
	"sync"
)

// ClassInfo holds information about a PHP class
type ClassInfo struct {
	Name          string
	Namespace     string
	FullName      string
	Parent        string
	Interfaces    []string
	Traits        []string
	IsAbstract    bool
	IsFinal       bool
	IsInterface   bool
	IsTrait       bool
	Methods       []MethodInfo
	Constructor   *MethodInfo
	FilePath      string
	UseStatements map[string]string // alias -> fully qualified name
}

// MethodInfo holds information about a PHP method
type MethodInfo struct {
	Name       string
	Visibility string // public, protected, private
	IsStatic   bool
	IsFinal    bool
	IsAbstract bool
	Params     string // Raw parameter string
	ReturnType string // Return type if specified
}

// Regex patterns for PHP parsing
var (
	namespaceRe   = regexp.MustCompile(`(?m)^\s*namespace\s+([^;]+);`)
	classRe       = regexp.MustCompile(`(?im)^\s*(abstract\s+|final\s+)?(class|interface|trait)\s+(\w+)(?:\s+extends\s+(\S+))?(?:\s+implements\s+([^{]+))?`)
	useTraitRe    = regexp.MustCompile(`(?m)^\s+use\s+([^;{]+)\s*[;{]`)
	useClassRe    = regexp.MustCompile(`(?m)^\s*use\s+([\\A-Za-z0-9_]+)(?:\s+as\s+(\w+))?;`)
	methodRe      = regexp.MustCompile(`(?m)^\s*(public|protected|private)?\s*(static\s+)?(final\s+)?(abstract\s+)?function\s+(\w+)\s*\(([^)]*)\)(?:\s*:\s*([?\\\w|]+))?`)
	constructorRe = regexp.MustCompile(`(?m)^\s*(public|protected|private)?\s*function\s+__construct\s*\(([^)]*)\)`)
	typeHintRe    = regexp.MustCompile(`(?:(\?)?([\\A-Za-z0-9_|]+)\s+)?(\$\w+)`)
)

// ParsePHPFiles parses multiple PHP files in parallel
func ParsePHPFiles(files []string, workers int) (map[string]*ClassInfo, error) {
	results := make(map[string]*ClassInfo)
	var mu sync.Mutex
	var wg sync.WaitGroup

	// Create work channel
	fileChan := make(chan string, len(files))
	for _, f := range files {
		fileChan <- f
	}
	close(fileChan)

	// Start workers
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for file := range fileChan {
				info, err := ParsePHPFile(file)
				if err != nil || info == nil {
					continue
				}
				mu.Lock()
				results[info.FullName] = info
				mu.Unlock()
			}
		}()
	}

	wg.Wait()
	return results, nil
}

// ParsePHPFile parses a single PHP file and extracts class information
func ParsePHPFile(filePath string) (*ClassInfo, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var content strings.Builder
	scanner := bufio.NewScanner(file)
	// Increase buffer size for large files
	buf := make([]byte, 0, 64*1024)
	scanner.Buffer(buf, 1024*1024)

	for scanner.Scan() {
		content.WriteString(scanner.Text())
		content.WriteString("\n")
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return parseContent(content.String(), filePath)
}

func parseContent(content string, filePath string) (*ClassInfo, error) {
	info := &ClassInfo{
		FilePath:      filePath,
		UseStatements: make(map[string]string),
	}

	// Extract namespace
	if matches := namespaceRe.FindStringSubmatch(content); len(matches) > 1 {
		info.Namespace = strings.TrimSpace(matches[1])
	}

	// Extract use statements (class imports)
	useMatches := useClassRe.FindAllStringSubmatch(content, -1)
	for _, match := range useMatches {
		if len(match) > 1 {
			fqn := strings.TrimPrefix(match[1], "\\")
			var alias string
			if len(match) > 2 && match[2] != "" {
				alias = match[2]
			} else {
				// Use the last part of the namespace as alias
				parts := strings.Split(fqn, "\\")
				alias = parts[len(parts)-1]
			}
			info.UseStatements[alias] = fqn
		}
	}

	// Extract class definition
	if matches := classRe.FindStringSubmatch(content); len(matches) > 3 {
		modifier := strings.TrimSpace(matches[1])
		classType := matches[2]
		info.Name = matches[3]

		info.IsAbstract = strings.Contains(modifier, "abstract")
		info.IsFinal = strings.Contains(modifier, "final")
		info.IsInterface = classType == "interface"
		info.IsTrait = classType == "trait"

		if len(matches) > 4 && matches[4] != "" {
			// Strip PHP comments (// or /*) from parent class name
			parentClass := matches[4]
			if idx := strings.Index(parentClass, "//"); idx != -1 {
				parentClass = parentClass[:idx]
			}
			if idx := strings.Index(parentClass, "/*"); idx != -1 {
				parentClass = parentClass[:idx]
			}
			parentClass = strings.TrimSpace(parentClass)
			// Use resolveTypeName to handle use statements for parent class
			info.Parent = strings.TrimPrefix(info.resolveTypeName(parentClass), "\\")
		}

		if len(matches) > 5 && matches[5] != "" {
			interfaces := strings.Split(matches[5], ",")
			for _, iface := range interfaces {
				iface = strings.TrimSpace(iface)
				if iface != "" {
					// Use resolveTypeName to handle use statements for interfaces
					info.Interfaces = append(info.Interfaces, strings.TrimPrefix(info.resolveTypeName(iface), "\\"))
				}
			}
		}
	} else {
		// No class found in file
		return nil, nil
	}

	// Build full name
	if info.Namespace != "" {
		info.FullName = info.Namespace + "\\" + info.Name
	} else {
		info.FullName = info.Name
	}

	// Extract constructor
	if matches := constructorRe.FindStringSubmatch(content); len(matches) > 2 {
		params := strings.TrimSpace(matches[2])
		info.Constructor = &MethodInfo{
			Name:       "__construct",
			Visibility: "public",
			Params:     info.resolveParamTypes(params),
		}
		if matches[1] != "" {
			info.Constructor.Visibility = matches[1]
		}
	}

	// Extract traits
	traitMatches := useTraitRe.FindAllStringSubmatch(content, -1)
	for _, match := range traitMatches {
		if len(match) > 1 {
			traits := strings.Split(match[1], ",")
			for _, trait := range traits {
				trait = strings.TrimSpace(trait)
				// Skip if it looks like a use statement for classes
				if trait != "" && !strings.Contains(trait, " as ") {
					info.Traits = append(info.Traits, normalizeClassName(trait, info.Namespace))
				}
			}
		}
	}

	// Extract methods
	methodMatches := methodRe.FindAllStringSubmatch(content, -1)
	for _, match := range methodMatches {
		method := MethodInfo{
			Visibility: "public", // Default
		}

		if len(match) > 1 && match[1] != "" {
			method.Visibility = match[1]
		}
		method.IsStatic = len(match) > 2 && strings.TrimSpace(match[2]) == "static"
		method.IsFinal = len(match) > 3 && strings.TrimSpace(match[3]) == "final"
		method.IsAbstract = len(match) > 4 && strings.TrimSpace(match[4]) == "abstract"

		if len(match) > 5 {
			method.Name = match[5]
		}

		if len(match) > 6 {
			method.Params = info.resolveParamTypes(strings.TrimSpace(match[6]))
		}

		if len(match) > 7 && match[7] != "" {
			method.ReturnType = info.resolveTypeName(strings.TrimSpace(match[7]))
		}

		// Skip magic methods (__construct, __destruct, etc.)
		if strings.HasPrefix(method.Name, "__") {
			continue
		}

		// Skip underscore-prefixed methods (internal methods like _resetState)
		if strings.HasPrefix(method.Name, "_") {
			continue
		}

		info.Methods = append(info.Methods, method)
	}

	return info, nil
}

// resolveParamTypes resolves type hints in a parameter string to fully qualified names
func (c *ClassInfo) resolveParamTypes(params string) string {
	if params == "" {
		return ""
	}

	var result []string
	// Split by comma, handling nested brackets
	depth := 0
	current := ""
	for _, ch := range params {
		switch ch {
		case '(', '[', '{', '<':
			depth++
			current += string(ch)
		case ')', ']', '}', '>':
			depth--
			current += string(ch)
		case ',':
			if depth == 0 {
				result = append(result, c.resolveParam(strings.TrimSpace(current)))
				current = ""
			} else {
				current += string(ch)
			}
		default:
			current += string(ch)
		}
	}
	if trimmed := strings.TrimSpace(current); trimmed != "" {
		result = append(result, c.resolveParam(trimmed))
	}

	return strings.Join(result, ", ")
}

// resolveParam resolves a single parameter's type hint
func (c *ClassInfo) resolveParam(param string) string {
	if param == "" {
		return ""
	}

	matches := typeHintRe.FindStringSubmatch(param)
	if matches == nil || len(matches) < 4 {
		return param
	}

	nullable := matches[1]
	typeHint := matches[2]
	varName := matches[3]

	if typeHint == "" {
		return param
	}

	// Handle union types (PHP 8+)
	if strings.Contains(typeHint, "|") {
		types := strings.Split(typeHint, "|")
		var resolvedTypes []string
		for _, t := range types {
			resolvedTypes = append(resolvedTypes, c.resolveTypeName(t))
		}
		typeHint = strings.Join(resolvedTypes, "|")
	} else {
		typeHint = c.resolveTypeName(typeHint)
	}

	// Find the default value if present
	defaultValue := ""
	if idx := strings.Index(param, "="); idx != -1 {
		defaultValue = param[idx:]
	}

	if nullable != "" {
		return "?" + typeHint + " " + varName + defaultValue
	}
	return typeHint + " " + varName + defaultValue
}

// resolveTypeName resolves a type name to its fully qualified form
func (c *ClassInfo) resolveTypeName(typeName string) string {
	typeName = strings.TrimSpace(typeName)
	if typeName == "" {
		return ""
	}

	// Handle nullable types
	if strings.HasPrefix(typeName, "?") {
		return "?" + c.resolveTypeName(typeName[1:])
	}

	// Skip built-in types
	builtInTypes := map[string]bool{
		"string": true, "int": true, "float": true, "bool": true,
		"array": true, "object": true, "callable": true, "iterable": true,
		"void": true, "null": true, "mixed": true, "never": true,
		"true": true, "false": true, "self": true, "static": true, "parent": true,
	}

	if builtInTypes[strings.ToLower(typeName)] {
		return typeName
	}

	// Already fully qualified
	if strings.HasPrefix(typeName, "\\") {
		return typeName
	}

	// Check use statements
	parts := strings.SplitN(typeName, "\\", 2)
	if fqn, ok := c.UseStatements[parts[0]]; ok {
		if len(parts) > 1 {
			return "\\" + fqn + "\\" + parts[1]
		}
		return "\\" + fqn
	}

	// If not in use statements and we have a namespace, it's a relative reference
	// e.g., "Product\Url" in namespace "Magento\Catalog\Model" -> "\Magento\Catalog\Model\Product\Url"
	if c.Namespace != "" {
		return "\\" + c.Namespace + "\\" + typeName
	}

	// Return with leading backslash for absolute reference
	return "\\" + typeName
}

// normalizeClassName converts a potentially relative class name to fully qualified
func normalizeClassName(name string, currentNamespace string) string {
	name = strings.TrimSpace(name)
	name = strings.TrimPrefix(name, "\\")
	return name
}

// GetInterceptableMethods returns methods that can be intercepted
func (c *ClassInfo) GetInterceptableMethods() []MethodInfo {
	var methods []MethodInfo
	for _, m := range c.Methods {
		// Can intercept: public, non-final, non-static methods
		// Note: Methods starting with _ are already filtered during parsing
		if m.Visibility == "public" && !m.IsFinal && !m.IsStatic {
			methods = append(methods, m)
		}
	}
	return methods
}

// CanBeIntercepted returns true if this class can have an interceptor
func (c *ClassInfo) CanBeIntercepted() bool {
	// Cannot intercept: interfaces, traits, final classes, abstract classes
	if c.IsInterface || c.IsTrait || c.IsFinal || c.IsAbstract {
		return false
	}

	// Cannot intercept already-generated classes in the generated/code directory
	// (Interceptor, Proxy, Factory classes that were auto-generated)
	// But we CAN intercept real classes that happen to end with these suffixes
	// (like Magento\Catalog\Block\Product\ImageFactory which is a real class)
	if strings.Contains(c.FilePath, "/generated/code/") {
		if strings.HasSuffix(c.Name, "Interceptor") ||
			strings.HasSuffix(c.Name, "Proxy") ||
			strings.HasSuffix(c.Name, "Factory") {
			return false
		}
	}

	return true
}

// GetConstructorParams returns the constructor parameters string
func (c *ClassInfo) GetConstructorParams() string {
	if c.Constructor != nil {
		return c.Constructor.Params
	}
	return ""
}

// GetConstructorArgs returns just the variable names from constructor params
func (c *ClassInfo) GetConstructorArgs() string {
	if c.Constructor == nil || c.Constructor.Params == "" {
		return ""
	}
	return ExtractArgNames(c.Constructor.Params)
}

// ExtractArgNames extracts variable names from a parameter string
func ExtractArgNames(params string) string {
	if params == "" {
		return ""
	}

	var args []string
	// Split by comma, but be careful of nested commas in default values
	depth := 0
	current := ""
	for _, ch := range params {
		switch ch {
		case '(', '[', '{', '<':
			depth++
			current += string(ch)
		case ')', ']', '}', '>':
			depth--
			current += string(ch)
		case ',':
			if depth == 0 {
				if arg := extractVarName(current); arg != "" {
					args = append(args, arg)
				}
				current = ""
			} else {
				current += string(ch)
			}
		default:
			current += string(ch)
		}
	}
	if arg := extractVarName(current); arg != "" {
		args = append(args, arg)
	}

	return strings.Join(args, ", ")
}

func extractVarName(param string) string {
	param = strings.TrimSpace(param)
	if param == "" {
		return ""
	}

	// Find the $variable in the parameter
	// e.g., "string $name = 'default'" -> "$name"
	varRe := regexp.MustCompile(`\$(\w+)`)
	if matches := varRe.FindStringSubmatch(param); len(matches) > 0 {
		return "$" + matches[1]
	}
	return ""
}
