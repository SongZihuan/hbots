// Package depguard enforces zero-coupling import boundaries across the HBots workspace.
//
// The six peer subsystems (auth, secret, httpclient, notify, ticket, cron) must not
// import each other, botgate, or hbots. Those subsystems and botgate must not
// import configuration loaders or CLI parsers. Only hbots may wire modules together.
//
// contract is the shared zero-dependency contract module. It may import only
// the Go standard library. botgate, hbots, and the six peer subsystems may
// import contract; contract must not import any of them.
package depguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// BotgateModule is the microkernel module path.
	BotgateModule = "github.com/SongZihuan/hbots/botgate"
	// HbotsModule is the assembly-layer module path.
	HbotsModule = "github.com/SongZihuan/hbots/hbots"
	// ContractModule is the shared zero-dependency contract module path.
	ContractModule = "github.com/SongZihuan/hbots/contract"
)

// PeerModules are the six independent business subsystem module paths.
var PeerModules = []string{
	"github.com/SongZihuan/hbots/auth",
	"github.com/SongZihuan/hbots/secret",
	"github.com/SongZihuan/hbots/httpclient",
	"github.com/SongZihuan/hbots/notify",
	"github.com/SongZihuan/hbots/ticket",
	"github.com/SongZihuan/hbots/cron",
}

// ForbiddenConfigLibs are configuration loaders and CLI parsers banned from
// peer subsystems and botgate.
var ForbiddenConfigLibs = []string{
	"github.com/knadh/koanf",
	"github.com/spf13/viper",
	"github.com/spf13/cobra",
	"github.com/spf13/pflag",
	"github.com/joho/godotenv",
	"github.com/kelseyhightower/envconfig",
	"github.com/ilyakaznacheev/cleanenv",
}

// PackageImports is one scanned package and the import paths it uses.
type PackageImports struct {
	Module     string
	ImportPath string
	Dir        string
	Imports    []string
}

// ModuleRequires is the require list of one module's go.mod.
type ModuleRequires struct {
	Module   string
	Requires []string
}

// Finding is a single dependency-boundary violation.
type Finding struct {
	Module string
	File   string
	Detail string
}

func (f Finding) String() string {
	if f.File != "" {
		return fmt.Sprintf("%s: %s: %s", f.Module, f.File, f.Detail)
	}
	return fmt.Sprintf("%s: %s", f.Module, f.Detail)
}

// CheckImports reports import-boundary violations in the given packages.
func CheckImports(pkgs []PackageImports) []Finding {
	var findings []Finding
	for _, pkg := range pkgs {
		for _, imp := range pkg.Imports {
			if detail := importViolation(pkg.Module, imp); detail != "" {
				findings = append(findings, Finding{
					Module: pkg.Module,
					File:   pkg.ImportPath,
					Detail: detail,
				})
			}
		}
	}
	sort.Slice(findings, func(i, j int) bool {
		return findings[i].String() < findings[j].String()
	})
	return findings
}

// CheckRequires reports go.mod require-boundary violations.
func CheckRequires(mods []ModuleRequires) []Finding {
	var findings []Finding
	for _, mod := range mods {
		for _, req := range mod.Requires {
			if detail := importViolation(mod.Module, req); detail != "" {
				findings = append(findings, Finding{
					Module: mod.Module,
					File:   "go.mod",
					Detail: detail,
				})
			}
		}
	}
	sort.Slice(findings, func(i, j int) bool {
		return findings[i].String() < findings[j].String()
	})
	return findings
}

func importViolation(module, imported string) string {
	imported = strings.TrimSpace(imported)
	if imported == "" {
		return ""
	}

	if module == ContractModule {
		if isStandardLibrary(imported) || matchesModule(imported, ContractModule) {
			return ""
		}
		return fmt.Sprintf("contract must import only the Go standard library, got %q", imported)
	}

	if isPeerModule(module) {
		if isPeerModule(imported) && modulePath(imported) != module {
			return fmt.Sprintf("peer subsystem must not import sibling %q", imported)
		}
		if matchesModule(imported, BotgateModule) {
			return fmt.Sprintf("peer subsystem must not import botgate (%q)", imported)
		}
		if matchesModule(imported, HbotsModule) {
			return fmt.Sprintf("peer subsystem must not import hbots (%q)", imported)
		}
		if lib := forbiddenConfigLib(imported); lib != "" {
			return fmt.Sprintf("peer subsystem must not import config/CLI library %q", imported)
		}
		return ""
	}

	if module == BotgateModule {
		if isPeerModule(imported) {
			return fmt.Sprintf("botgate must not import peer subsystem %q; only hbots wires modules", imported)
		}
		if matchesModule(imported, HbotsModule) {
			return fmt.Sprintf("botgate must not import hbots (%q)", imported)
		}
		if lib := forbiddenConfigLib(imported); lib != "" {
			return fmt.Sprintf("botgate must not import config/CLI library %q", imported)
		}
	}

	return ""
}

func isPeerModule(path string) bool {
	mod := modulePath(path)
	for _, peer := range PeerModules {
		if mod == peer {
			return true
		}
	}
	return false
}

func matchesModule(importPath, module string) bool {
	return importPath == module || strings.HasPrefix(importPath, module+"/")
}

func modulePath(importPath string) string {
	for _, peer := range PeerModules {
		if matchesModule(importPath, peer) {
			return peer
		}
	}
	if matchesModule(importPath, BotgateModule) {
		return BotgateModule
	}
	if matchesModule(importPath, HbotsModule) {
		return HbotsModule
	}
	if matchesModule(importPath, ContractModule) {
		return ContractModule
	}
	return importPath
}

func isStandardLibrary(importPath string) bool {
	if importPath == "C" {
		return true
	}
	if importPath == "" || strings.HasPrefix(importPath, ".") {
		return false
	}
	elem, _, _ := strings.Cut(importPath, "/")
	return elem != "" && !strings.Contains(elem, ".")
}

func forbiddenConfigLib(importPath string) string {
	for _, lib := range ForbiddenConfigLibs {
		if matchesModule(importPath, lib) {
			return lib
		}
	}
	return ""
}

// ScanWorkspace parses Go imports and go.mod requires under the repository root.
func ScanWorkspace(root string) ([]PackageImports, []ModuleRequires, error) {
	modules := append([]string{}, PeerModules...)
	modules = append(modules, BotgateModule, HbotsModule, ContractModule)

	var pkgs []PackageImports
	var mods []ModuleRequires
	for _, module := range modules {
		dir := filepath.Join(root, moduleDir(module))
		mod, err := scanGoMod(module, filepath.Join(dir, "go.mod"))
		if err != nil {
			return nil, nil, err
		}
		mods = append(mods, mod)

		found, err := scanModuleImports(module, dir)
		if err != nil {
			return nil, nil, err
		}
		pkgs = append(pkgs, found...)
	}
	return pkgs, mods, nil
}

func moduleDir(module string) string {
	switch module {
	case BotgateModule:
		return "botgate"
	case HbotsModule:
		return "hbots"
	case ContractModule:
		return "contract"
	default:
		return strings.TrimPrefix(module, "github.com/SongZihuan/hbots/")
	}
}

func scanGoMod(module, path string) (ModuleRequires, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ModuleRequires{}, fmt.Errorf("read %s: %w", path, err)
	}
	return ModuleRequires{Module: module, Requires: parseRequires(string(data))}, nil
}

func parseRequires(content string) []string {
	var requires []string
	inBlock := false
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		if strings.HasPrefix(line, "require (") {
			inBlock = true
			continue
		}
		if inBlock {
			if line == ")" {
				inBlock = false
				continue
			}
			fields := strings.Fields(line)
			if len(fields) > 0 {
				requires = append(requires, fields[0])
			}
			continue
		}
		if strings.HasPrefix(line, "require ") {
			fields := strings.Fields(strings.TrimPrefix(line, "require "))
			if len(fields) > 0 {
				requires = append(requires, fields[0])
			}
		}
	}
	return requires
}

func scanModuleImports(module, dir string) ([]PackageImports, error) {
	fset := token.NewFileSet()
	byPkg := map[string]*PackageImports{}

	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		pkgDir := filepath.Dir(path)
		entry, ok := byPkg[pkgDir]
		if !ok {
			entry = &PackageImports{
				Module:     module,
				ImportPath: packageImportPath(module, dir, pkgDir),
				Dir:        pkgDir,
			}
			byPkg[pkgDir] = entry
		}
		for _, spec := range file.Imports {
			imp := strings.Trim(spec.Path.Value, `"`)
			entry.Imports = appendUnique(entry.Imports, imp)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	out := make([]PackageImports, 0, len(byPkg))
	for _, pkg := range byPkg {
		sort.Strings(pkg.Imports)
		out = append(out, *pkg)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ImportPath < out[j].ImportPath
	})
	return out, nil
}

func packageImportPath(module, moduleDir, pkgDir string) string {
	rel, err := filepath.Rel(moduleDir, pkgDir)
	if err != nil || rel == "." {
		return module
	}
	return module + "/" + filepath.ToSlash(rel)
}

func appendUnique(items []string, value string) []string {
	for _, item := range items {
		if item == value {
			return items
		}
	}
	return append(items, value)
}

// CheckEnvReads reports os.Getenv / os.LookupEnv / os.Environ uses in peer subsystems.
func CheckEnvReads(root string) ([]Finding, error) {
	var findings []Finding
	for _, module := range PeerModules {
		dir := filepath.Join(root, moduleDir(module))
		found, err := scanEnvReads(module, dir)
		if err != nil {
			return nil, err
		}
		findings = append(findings, found...)
	}
	sort.Slice(findings, func(i, j int) bool {
		return findings[i].String() < findings[j].String()
	})
	return findings, nil
}

func scanEnvReads(module, dir string) ([]Finding, error) {
	fset := token.NewFileSet()
	var findings []Finding
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		osNames, dotImported := osImportNames(file)
		rel, _ := filepath.Rel(dir, path)
		record := func(name string) {
			findings = append(findings, Finding{
				Module: module,
				File:   filepath.ToSlash(rel),
				Detail: fmt.Sprintf("peer subsystem must not read environment via os.%s", name),
			})
		}
		skip := skippedEnvIdents(file)
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				ident, ok := node.X.(*ast.Ident)
				if ok && osNames[ident.Name] && isEnvRead(node.Sel.Name) {
					record(node.Sel.Name)
				}
			case *ast.Ident:
				if !dotImported || !isEnvRead(node.Name) {
					return true
				}
				if _, ignored := skip[node]; ignored {
					return true
				}
				record(node.Name)
			}
			return true
		})
		return nil
	})
	return findings, err
}

func osImportNames(file *ast.File) (map[string]bool, bool) {
	names := map[string]bool{}
	dotImported := false
	for _, spec := range file.Imports {
		if strings.Trim(spec.Path.Value, `"`) != "os" {
			continue
		}
		if spec.Name == nil {
			names["os"] = true
			continue
		}
		switch spec.Name.Name {
		case "_":
		case ".":
			dotImported = true
		default:
			names[spec.Name.Name] = true
		}
	}
	return names, dotImported
}

func isEnvRead(name string) bool {
	switch name {
	case "Getenv", "LookupEnv", "Environ":
		return true
	default:
		return false
	}
}

// skippedEnvIdents marks identifier nodes that are declarations, selector
// members, or composite-literal keys. Dot-import checks ignore those so
// x.Getenv and struct fields named Getenv are not treated as os.Getenv.
func skippedEnvIdents(file *ast.File) map[*ast.Ident]struct{} {
	skip := map[*ast.Ident]struct{}{}
	mark := func(idents ...*ast.Ident) {
		for _, ident := range idents {
			if ident != nil {
				skip[ident] = struct{}{}
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.SelectorExpr:
			mark(node.Sel)
		case *ast.KeyValueExpr:
			if ident, ok := node.Key.(*ast.Ident); ok {
				mark(ident)
			}
		case *ast.FuncDecl:
			mark(node.Name)
		case *ast.Field:
			mark(node.Names...)
		case *ast.ValueSpec:
			mark(node.Names...)
		case *ast.TypeSpec:
			mark(node.Name)
		case *ast.AssignStmt:
			if node.Tok == token.DEFINE {
				for _, lhs := range node.Lhs {
					if ident, ok := lhs.(*ast.Ident); ok {
						mark(ident)
					}
				}
			}
		case *ast.LabeledStmt:
			mark(node.Label)
		case *ast.BranchStmt:
			mark(node.Label)
		case *ast.ImportSpec:
			mark(node.Name)
		}
		return true
	})
	return skip
}

// FindRoot walks upward from start until go.work is found.
func FindRoot(start string) (string, error) {
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.work not found from %s", start)
		}
		dir = parent
	}
}
