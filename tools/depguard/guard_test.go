package depguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckImportsAllowsCleanGraph(t *testing.T) {
	t.Parallel()

	findings := CheckImports([]PackageImports{
		{Module: PeerModules[0], ImportPath: PeerModules[0], Imports: []string{"fmt", "strings", ContractModule}},
		{Module: BotgateModule, ImportPath: BotgateModule, Imports: []string{"fmt", "github.com/SongZihuan/hbots/botgate/pkg/gate", ContractModule}},
		{Module: HbotsModule, ImportPath: HbotsModule, Imports: []string{BotgateModule, PeerModules[0], ContractModule, "github.com/spf13/cobra"}},
		{Module: ContractModule, ImportPath: ContractModule, Imports: []string{"context", "fmt", "strings"}},
	})
	if len(findings) != 0 {
		t.Fatalf("expected clean graph, got %v", findings)
	}
}

func TestCheckImportsRejectsPeerToPeerImport(t *testing.T) {
	t.Parallel()

	findings := CheckImports([]PackageImports{{
		Module:     "github.com/SongZihuan/hbots/auth",
		ImportPath: "github.com/SongZihuan/hbots/auth",
		Imports:    []string{"github.com/SongZihuan/hbots/secret"},
	}})
	assertFindingContains(t, findings, "must not import sibling")
}

func TestCheckImportsRejectsPeerImportingBotgate(t *testing.T) {
	t.Parallel()

	findings := CheckImports([]PackageImports{{
		Module:     "github.com/SongZihuan/hbots/httpclient",
		ImportPath: "github.com/SongZihuan/hbots/httpclient",
		Imports:    []string{"github.com/SongZihuan/hbots/botgate/pkg/plugin"},
	}})
	assertFindingContains(t, findings, "must not import botgate")
}

func TestCheckImportsRejectsPeerImportingHbots(t *testing.T) {
	t.Parallel()

	findings := CheckImports([]PackageImports{{
		Module:     "github.com/SongZihuan/hbots/notify",
		ImportPath: "github.com/SongZihuan/hbots/notify",
		Imports:    []string{"github.com/SongZihuan/hbots/hbots/internal/server"},
	}})
	assertFindingContains(t, findings, "must not import hbots")
}

func TestCheckImportsRejectsPeerConfigLibrary(t *testing.T) {
	t.Parallel()

	findings := CheckImports([]PackageImports{{
		Module:     "github.com/SongZihuan/hbots/ticket",
		ImportPath: "github.com/SongZihuan/hbots/ticket",
		Imports:    []string{"github.com/knadh/koanf/v2"},
	}})
	assertFindingContains(t, findings, "config/CLI library")
}

func TestCheckImportsRejectsBotgateConfigLibrary(t *testing.T) {
	t.Parallel()

	findings := CheckImports([]PackageImports{{
		Module:     BotgateModule,
		ImportPath: BotgateModule,
		Imports:    []string{"github.com/spf13/cobra"},
	}})
	assertFindingContains(t, findings, "botgate must not import config/CLI library")
}

func TestCheckImportsAllowsConsumersToImportContract(t *testing.T) {
	t.Parallel()

	findings := CheckImports([]PackageImports{
		{Module: "github.com/SongZihuan/hbots/httpclient", ImportPath: "github.com/SongZihuan/hbots/httpclient", Imports: []string{ContractModule}},
		{Module: BotgateModule, ImportPath: BotgateModule, Imports: []string{ContractModule}},
		{Module: HbotsModule, ImportPath: HbotsModule, Imports: []string{ContractModule}},
	})
	if len(findings) != 0 {
		t.Fatalf("expected contract imports to be allowed, got %v", findings)
	}
}

func TestCheckImportsRejectsContractThirdPartyImport(t *testing.T) {
	t.Parallel()

	findings := CheckImports([]PackageImports{{
		Module:     ContractModule,
		ImportPath: ContractModule,
		Imports:    []string{"github.com/google/uuid"},
	}})
	assertFindingContains(t, findings, "only the Go standard library")
}

func TestCheckImportsRejectsContractImportingRepoModules(t *testing.T) {
	t.Parallel()

	findings := CheckImports([]PackageImports{
		{Module: ContractModule, ImportPath: ContractModule, Imports: []string{BotgateModule}},
		{Module: ContractModule, ImportPath: ContractModule, Imports: []string{"github.com/SongZihuan/hbots/secret"}},
		{Module: ContractModule, ImportPath: ContractModule, Imports: []string{HbotsModule}},
	})
	if len(findings) != 3 {
		t.Fatalf("expected 3 findings, got %v", findings)
	}
	assertFindingContains(t, findings, "only the Go standard library")
}

func TestCheckRequiresRejectsContractRequire(t *testing.T) {
	t.Parallel()

	findings := CheckRequires([]ModuleRequires{{
		Module:   ContractModule,
		Requires: []string{"golang.org/x/sys"},
	}})
	assertFindingContains(t, findings, "only the Go standard library")
}

func TestCheckImportsRejectsBotgateWiringPeer(t *testing.T) {
	t.Parallel()

	findings := CheckImports([]PackageImports{{
		Module:     BotgateModule,
		ImportPath: BotgateModule,
		Imports:    []string{"github.com/SongZihuan/hbots/cron"},
	}})
	assertFindingContains(t, findings, "only hbots wires modules")
}

func TestCheckRequiresRejectsForbiddenModuleRequire(t *testing.T) {
	t.Parallel()

	findings := CheckRequires([]ModuleRequires{{
		Module:   "github.com/SongZihuan/hbots/cron",
		Requires: []string{"github.com/spf13/pflag"},
	}})
	assertFindingContains(t, findings, "config/CLI library")
}

func TestParseRequiresReadsBlockAndSingleLine(t *testing.T) {
	t.Parallel()

	got := parseRequires(`module example

go 1.27.5

require github.com/spf13/cobra v1.10.2

require (
	github.com/knadh/koanf/v2 v2.4.1
	github.com/joho/godotenv v1.5.1 // indirect
)
`)
	want := []string{
		"github.com/spf13/cobra",
		"github.com/knadh/koanf/v2",
		"github.com/joho/godotenv",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("parseRequires = %v, want %v", got, want)
	}
}

func TestWorkspaceHonorsDependencyGuard(t *testing.T) {
	root, err := FindRoot(".")
	if err != nil {
		t.Fatal(err)
	}

	pkgs, mods, err := ScanWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	if findings := CheckImports(pkgs); len(findings) != 0 {
		t.Fatalf("workspace import guard failed:\n%s", joinFindings(findings))
	}
	if findings := CheckRequires(mods); len(findings) != 0 {
		t.Fatalf("workspace go.mod guard failed:\n%s", joinFindings(findings))
	}
	envFindings, err := CheckEnvReads(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(envFindings) != 0 {
		t.Fatalf("workspace env-read guard failed:\n%s", joinFindings(envFindings))
	}
}

func TestScanDetectsInjectedPeerImport(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.work"), "go 1.27.5\n")
	writePeerSkeleton(t, root, "auth", `package auth

import "github.com/SongZihuan/hbots/secret"
`)
	for _, name := range []string{"secret", "httpclient", "notify", "ticket", "cron"} {
		writePeerSkeleton(t, root, name, "package "+name+"\n")
	}
	writeModuleSkeleton(t, root, "botgate", "github.com/SongZihuan/hbots/botgate", "package botgate\n")
	writeModuleSkeleton(t, root, "hbots", "github.com/SongZihuan/hbots/hbots", "package hbots\n")
	writeModuleSkeleton(t, root, "contract", ContractModule, "package contract\n")

	pkgs, _, err := ScanWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, CheckImports(pkgs), "must not import sibling")
}

func TestScanDetectsContractNonStdlibImport(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.work"), "go 1.27.5\n")
	for _, name := range []string{"auth", "secret", "httpclient", "notify", "ticket", "cron"} {
		writePeerSkeleton(t, root, name, "package "+name+"\n")
	}
	writeModuleSkeleton(t, root, "botgate", BotgateModule, "package botgate\n")
	writeModuleSkeleton(t, root, "hbots", HbotsModule, "package hbots\n")
	writeModuleSkeleton(t, root, "contract", ContractModule, `package contract

import "github.com/google/uuid"
`)

	pkgs, _, err := ScanWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, CheckImports(pkgs), "only the Go standard library")
}

func TestCheckEnvReadsRejectsGetenv(t *testing.T) {
	root := t.TempDir()
	writePeerSkeleton(t, root, "auth", `package auth

import "os"

func leak() string { return os.Getenv("AUTH_DB") }
`)
	findings, err := scanEnvReads("github.com/SongZihuan/hbots/auth", filepath.Join(root, "auth"))
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, findings, "os.Getenv")
}

func TestCheckEnvReadsRejectsAliasedAndDotImports(t *testing.T) {
	root := t.TempDir()
	writePeerSkeleton(t, root, "auth", `package auth

import stdos "os"

func leak() string { return stdos.Getenv("AUTH_DB") }
`)
	findings, err := scanEnvReads("github.com/SongZihuan/hbots/auth", filepath.Join(root, "auth"))
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, findings, "os.Getenv")

	writePeerSkeleton(t, root, "secret", `package secret

import . "os"

func leak() (string, bool) { return LookupEnv("SECRET_STORE") }
`)
	findings, err = scanEnvReads("github.com/SongZihuan/hbots/secret", filepath.Join(root, "secret"))
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, findings, "os.LookupEnv")
}

func TestCheckEnvReadsRejectsDotImportValueReferences(t *testing.T) {
	root := t.TempDir()
	writePeerSkeleton(t, root, "auth", `package auth

import . "os"

func leak() {
	fn := Getenv
	_ = fn
}
`)
	findings, err := scanEnvReads("github.com/SongZihuan/hbots/auth", filepath.Join(root, "auth"))
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, findings, "os.Getenv")

	writePeerSkeleton(t, root, "secret", `package secret

import . "os"

func use(func(string) (string, bool)) {}

func leak() { use(LookupEnv) }
`)
	findings, err = scanEnvReads("github.com/SongZihuan/hbots/secret", filepath.Join(root, "secret"))
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, findings, "os.LookupEnv")

	writePeerSkeleton(t, root, "httpclient", `package httpclient

import . "os"

func leak() []string { return (Environ)() }
`)
	findings, err = scanEnvReads("github.com/SongZihuan/hbots/httpclient", filepath.Join(root, "httpclient"))
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, findings, "os.Environ")
}

func TestCheckEnvReadsIgnoresDotImportMemberAndFieldNames(t *testing.T) {
	root := t.TempDir()
	writePeerSkeleton(t, root, "notify", `package notify

import . "os"

type box struct {
	Getenv string
}

func (b box) LookupEnv() string { return b.Getenv }

func leak(b box) string {
	_ = map[string]string{}
	return b.LookupEnv() + box{Getenv: "ok"}.Getenv
}
`)
	findings, err := scanEnvReads("github.com/SongZihuan/hbots/notify", filepath.Join(root, "notify"))
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected member and field names to be ignored, got %v", findings)
	}
}

func assertFindingContains(t *testing.T, findings []Finding, needle string) {
	t.Helper()
	if len(findings) == 0 {
		t.Fatalf("expected a finding containing %q, guard passed", needle)
	}
	joined := joinFindings(findings)
	if !strings.Contains(joined, needle) {
		t.Fatalf("findings %q do not contain %q", joined, needle)
	}
}

func joinFindings(findings []Finding) string {
	parts := make([]string, 0, len(findings))
	for _, finding := range findings {
		parts = append(parts, finding.String())
	}
	return strings.Join(parts, "\n")
}

func writePeerSkeleton(t *testing.T, root, name, source string) {
	t.Helper()
	writeModuleSkeleton(t, root, name, "github.com/SongZihuan/hbots/"+name, source)
}

func writeModuleSkeleton(t *testing.T, root, dir, module, source string) {
	t.Helper()
	modDir := filepath.Join(root, dir)
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(modDir, "go.mod"), "module "+module+"\n\ngo 1.27.5\n")
	writeFile(t, filepath.Join(modDir, dir+".go"), source)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
