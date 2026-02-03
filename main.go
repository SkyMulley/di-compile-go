package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"magento-di-compile/pkg/config"
	"magento-di-compile/pkg/generator"
	"magento-di-compile/pkg/parser"
	"magento-di-compile/pkg/resolver"
	"magento-di-compile/pkg/scanner"
)

func main() {
	// CLI flags
	rootPath := flag.String("path", ".", "Path to Magento root directory")
	workers := flag.Int("workers", runtime.NumCPU(), "Number of parallel workers")
	verbose := flag.Bool("verbose", false, "Verbose output")
	benchmarkOnly := flag.Bool("benchmark", false, "Only benchmark, don't generate files")
	outputDir := flag.String("output", "", "Output directory for generated code (default: <path>/generated/code)")
	metadataDir := flag.String("metadata", "", "Output directory for metadata (default: <path>/generated/metadata)")
	flag.Parse()

	absPath, err := filepath.Abs(*rootPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving path: %v\n", err)
		os.Exit(1)
	}

	// Set default output directories
	if *outputDir == "" {
		*outputDir = filepath.Join(absPath, "generated", "code")
	}
	if *metadataDir == "" {
		*metadataDir = filepath.Join(absPath, "generated", "metadata")
	}

	fmt.Printf("Magento DI Compile (Go)\n")
	fmt.Printf("=======================\n")
	fmt.Printf("Root path: %s\n", absPath)
	fmt.Printf("Workers: %d\n", *workers)
	if !*benchmarkOnly {
		fmt.Printf("Output: %s\n", *outputDir)
		fmt.Printf("Metadata: %s\n", *metadataDir)
	}
	fmt.Println()

	totalStart := time.Now()

	// Step 1: Scan for PHP files
	fmt.Print("Scanning for PHP files... ")
	scanStart := time.Now()
	phpFiles, err := scanner.ScanPHPFiles(absPath, *workers)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error scanning files: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("found %d files (%.2fs)\n", len(phpFiles), time.Since(scanStart).Seconds())

	// Step 2: Parse PHP files for class definitions
	fmt.Print("Parsing PHP classes... ")
	parseStart := time.Now()
	classes, err := parser.ParsePHPFiles(phpFiles, *workers)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing files: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("found %d classes (%.2fs)\n", len(classes), time.Since(parseStart).Seconds())

	if *verbose {
		fmt.Println("\nSample classes found:")
		count := 0
		for name, info := range classes {
			if count >= 10 {
				break
			}
			fmt.Printf("  - %s (methods: %d)\n", name, len(info.Methods))
			count++
		}
	}

	// Step 3: Parse di.xml files
	fmt.Print("Parsing di.xml files... ")
	diStart := time.Now()
	diConfig, err := config.ParseDiXmlFiles(absPath, *workers)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing di.xml: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("found %d plugins, %d preferences, %d virtualTypes (%.2fs)\n",
		len(diConfig.Plugins), len(diConfig.Preferences), len(diConfig.VirtualTypes),
		time.Since(diStart).Seconds())

	if *verbose {
		fmt.Println("\nSample plugins found:")
		count := 0
		for className, plugins := range diConfig.Plugins {
			if count >= 5 {
				break
			}
			fmt.Printf("  - %s: %d plugins\n", className, len(plugins))
			count++
		}
	}

	// Step 3b: Parse extension_attributes.xml files and find extensible interfaces
	fmt.Print("Parsing extension_attributes.xml files... ")
	extAttrStart := time.Now()
	extAttrConfig, err := config.ParseExtensionAttributesXmlFiles(absPath, *workers)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing extension_attributes.xml: %v\n", err)
		os.Exit(1)
	}

	// Also find interfaces that extend ExtensibleDataInterface
	extensibleInterfaces := resolver.FindExtensibleDataInterfaces(classes)
	extAttrConfig.AddExtensibleDataInterfaces(extensibleInterfaces)

	fmt.Printf("found %d interfaces with extensions (%.2fs)\n",
		len(extAttrConfig.InterfacesWithExtensions), time.Since(extAttrStart).Seconds())

	// Step 4: Resolve which classes need interceptors
	fmt.Print("Resolving intercepted classes... ")
	resolveStart := time.Now()
	intercepted := resolver.ResolveInterceptedClasses(classes, diConfig)
	fmt.Printf("found %d classes needing interceptors (%.2fs)\n",
		len(intercepted), time.Since(resolveStart).Seconds())

	if *verbose {
		fmt.Println("\nSample intercepted classes:")
		count := 0
		for className, methods := range intercepted {
			if count >= 10 {
				break
			}
			fmt.Printf("  - %s (intercepted methods: %d)\n", className, len(methods))
			count++
		}
	}

	// Step 5: Identify proxies and factories needed (scans constructors for type hints)
	fmt.Print("Identifying proxies and factories... ")
	proxyStart := time.Now()
	proxies, factories := resolver.ResolveProxiesAndFactories(diConfig, classes, extAttrConfig)
	fmt.Printf("found %d proxies, %d factories (%.2fs)\n",
		len(proxies), len(factories), time.Since(proxyStart).Seconds())

	if *verbose {
		// Count factory types
		interfaceFactories := 0
		extensionFactories := 0
		collectionFactories := 0
		otherFactories := 0
		for _, f := range factories {
			switch {
			case strings.HasSuffix(f, "InterfaceFactory"):
				interfaceFactories++
			case strings.HasSuffix(f, "ExtensionFactory"):
				extensionFactories++
			case strings.HasSuffix(f, "CollectionFactory"):
				collectionFactories++
			default:
				otherFactories++
			}
		}
		fmt.Println("\nFactory breakdown:")
		fmt.Printf("  InterfaceFactory:   %d\n", interfaceFactories)
		fmt.Printf("  ExtensionFactory:   %d\n", extensionFactories)
		fmt.Printf("  CollectionFactory:  %d\n", collectionFactories)
		fmt.Printf("  Other factories:    %d\n", otherFactories)
	}

	analysisTime := time.Since(totalStart)
	fmt.Println()
	fmt.Printf("Analysis complete: %.2fs\n", analysisTime.Seconds())

	// Summary
	fmt.Println("\nSummary:")
	fmt.Printf("  PHP files scanned:      %d\n", len(phpFiles))
	fmt.Printf("  Classes discovered:     %d\n", len(classes))
	fmt.Printf("  Plugins defined:        %d\n", len(diConfig.Plugins))
	fmt.Printf("  Preferences defined:    %d\n", len(diConfig.Preferences))
	fmt.Printf("  Virtual types defined:  %d\n", len(diConfig.VirtualTypes))
	fmt.Printf("  Classes to intercept:   %d\n", len(intercepted))
	fmt.Printf("  Proxies to generate:    %d\n", len(proxies))
	fmt.Printf("  Factories to generate:  %d\n", len(factories))

	if *benchmarkOnly {
		fmt.Println("\nBenchmark mode - no files generated")
		return
	}

	// Code generation
	fmt.Println("\n=======================")
	fmt.Println("Generating code...")
	fmt.Println()

	gen := generator.NewGenerator(*outputDir, *metadataDir, *workers)
	stats := &generator.Stats{}

	// Generate interceptors
	fmt.Print("Generating interceptors... ")
	interceptorStart := time.Now()
	gen.GenerateInterceptors(intercepted, classes, stats)
	fmt.Printf("%d generated (%.2fs)\n", stats.Interceptors, time.Since(interceptorStart).Seconds())

	// Generate proxies
	fmt.Print("Generating proxies... ")
	proxyGenStart := time.Now()
	gen.GenerateProxies(proxies, classes, stats)
	fmt.Printf("%d generated (%.2fs)\n", stats.Proxies, time.Since(proxyGenStart).Seconds())

	// Generate factories
	fmt.Print("Generating factories... ")
	factoryStart := time.Now()
	gen.GenerateFactories(factories, stats)
	fmt.Printf("%d generated (%.2fs)\n", stats.Factories, time.Since(factoryStart).Seconds())

	// Generate Extension and ExtensionInterface classes
	fmt.Print("Generating extensions... ")
	extensionStart := time.Now()
	extensionClasses := convertExtensionAttrs(extAttrConfig.GetExtensionClasses())
	gen.GenerateExtensions(extensionClasses, stats)
	fmt.Printf("%d generated (%.2fs)\n", stats.Extensions, time.Since(extensionStart).Seconds())

	// Generate metadata
	fmt.Print("Generating metadata... ")
	metadataStart := time.Now()
	if err := gen.GenerateInterceptionMetadata(intercepted, classes); err != nil {
		fmt.Fprintf(os.Stderr, "Error generating metadata: %v\n", err)
	}
	fmt.Printf("done (%.2fs)\n", time.Since(metadataStart).Seconds())

	totalTime := time.Since(totalStart)

	fmt.Println()
	fmt.Printf("=======================\n")
	fmt.Printf("Total time: %.2fs\n", totalTime.Seconds())
	stats.PrintSummary()

	if stats.Errors > 0 {
		fmt.Printf("\nWarning: %d errors occurred during generation\n", stats.Errors)
	}

	fmt.Println("\nGenerated code and dependency injection configuration successfully.")
}

// convertExtensionAttrs converts extension attributes from config format to generator format
func convertExtensionAttrs(configAttrs map[string][]config.ExtensionAttribute) map[string][]generator.ExtensionAttribute {
	result := make(map[string][]generator.ExtensionAttribute)
	for iface, attrs := range configAttrs {
		genAttrs := make([]generator.ExtensionAttribute, len(attrs))
		for i, attr := range attrs {
			genAttrs[i] = generator.ExtensionAttribute{
				Code: attr.Code,
				Type: attr.Type,
			}
		}
		result[iface] = genAttrs
	}
	return result
}
