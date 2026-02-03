## WARNING
This module is in early development. Due to the nature of code compiling with Magento, it's expected for custom modules to break after compiling using this tool, do not use this on production sites unless you've thoroughly tested your site functionality on a staging environment.

# Magento DI Compile (Go)

A high-performance Go implementation of Magento 2's dependency injection compilation process. This tool analyzes a Magento installation and generates PHP code for the DI container system, including interceptors, proxies, factories, and extension attributes.

## Performance Gains

Testing has seen up to 6x faster Di Compile using the Go implementation on larger sites.

Below shows the performance change on a blank 2.4.8 Magento 2 site with Hyva Theme and Checkout installed.

| Step | Go Time |
|------|---------|
| Scan PHP files | 3.14s |
| Parse classes | 11.24s |
| Parse di.xml | 1.70s |
| Parse extension_attributes.xml | 1.17s |
| Code generation | 0.95s |
| **Total** | **19.24s** |

*vs PHP: 47 seconds*

## Features

- **Parallel processing** - Configurable worker pool for fast scanning and parsing
- **Complete DI compilation** - Generates interceptors, proxies, factories, and extension classes
- **XML configuration parsing** - Reads `di.xml` and `extension_attributes.xml` files
- **Metadata generation** - Creates interception metadata for runtime optimization

## Installation

```bash
go build -o magento-di-compile
```

## Usage

```bash
# Basic usage
./magento-di-compile --path /path/to/magento

# With options
./magento-di-compile --path /path/to/magento \
  --workers 8 \
  --verbose \
  --output /custom/generated/code \
  --metadata /custom/generated/metadata

# Benchmark mode (analysis only, skip code generation)
./magento-di-compile --path /path/to/magento --benchmark
```

### Command Line Options

| Flag | Description | Default |
|------|-------------|---------|
| `--path` | Root path of Magento installation | Current directory |
| `--workers` | Number of parallel workers | CPU count |
| `--verbose` | Show detailed output | false |
| `--benchmark` | Run analysis only, skip generation | false |
| `--output` | Output directory for generated code | `{path}/generated/code` |
| `--metadata` | Output directory for metadata | `{path}/generated/metadata` |

## What It Does

The tool performs the following steps:

1. **Scan** - Finds all PHP files in `app/code`, `vendor`, `lib`, and `generated/code`
2. **Parse** - Extracts class definitions, methods, and metadata from PHP files
3. **DI Config** - Parses `di.xml` files for plugins, preferences, and virtual types
4. **Extension Attributes** - Parses `extension_attributes.xml` for extensible interfaces
5. **Resolve** - Determines which classes need interceptors, proxies, and factories
6. **Generate** - Creates PHP code for all DI artifacts
7. **Metadata** - Generates interception configuration metadata