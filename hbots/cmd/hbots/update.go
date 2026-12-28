package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/client/daemon"
	"github.com/SongZihuan/hbots/hbots/internal/server/host"
)

const updateRepo = "SongZihuan/hbots"

var (
	updateAPIBase, updateDownloadBase        = "https://api.github.com", ""
	updateGOOS, updateGOARCH                 = runtime.GOOS, runtime.GOARCH
	updateHTTPClient                         = &http.Client{Timeout: 60 * time.Second}
	updateExecutable                         = os.Executable
	updateProbeServer, updateProbeDaemon     = probeLocalServer, probeLocalDaemon
	updateRestartServer, updateRestartDaemon = restartLocalServer, restartLocalDaemon
)

func newUpdateCmd() *cobra.Command {
	var check, rc, restart bool
	var wantVersion string
	cmd := &cobra.Command{Use: "update", Short: "从 GitHub Releases 检查并升级 hbots 二进制", Args: cobra.NoArgs,
		Long: "从 SongZihuan/hbots 公开 Release 下载当前系统与架构归档，校验 checksums.txt 的 SHA256 后原子替换当前可执行文件。不会改写或删除 ~/.hbots/ 下的配置、数据与密钥。\n\n默认安装最新正式版（/releases/latest，跳过 Pre-release）。--rc 安装滚动 rc 预发布；--version 安装指定版本（兼容 0.1.0 与 v0.1.0）。--check 只打印当前版本与目标版本。替换后默认仅提示重启命令；--restart 才会重启已在运行的后台进程。",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			return runUpdate(ctx, cmd.OutOrStdout(), check, rc, restart, wantVersion, cmd.Flags().Changed("version"))
		}}
	cmd.Flags().BoolVar(&check, "check", false, "只检查并打印当前版本与目标版本，不下载、不解压、不替换")
	cmd.Flags().BoolVar(&rc, "rc", false, "安装最新滚动 rc 预发布（标签 rc）")
	cmd.Flags().StringVar(&wantVersion, "version", "", "安装指定版本（兼容 0.1.0 与 v0.1.0）")
	cmd.Flags().BoolVar(&restart, "restart", false, "替换成功后平滑重启正在运行的 hbots server 与 hbots client daemon")
	return cmd
}

func runUpdate(ctx context.Context, out io.Writer, check, rc, restart bool, wantVersion string, versionSet bool) error {
	tag, display, err := resolveUpdateTarget(ctx, rc, wantVersion, versionSet)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "当前版本：%s\n目标版本：%s\n", version, display); err != nil {
		return err
	}
	if check {
		return nil
	}
	if tag != "rc" && updateVersionsEqual(version, display) {
		_, err := fmt.Fprintln(out, "已是目标版本，无需替换。")
		return err
	}
	exe, err := updateExecutable()
	if err != nil {
		return fmt.Errorf("定位当前可执行文件失败：%w", err)
	}
	if resolved, evalErr := filepath.EvalSymlinks(exe); evalErr == nil {
		exe = resolved
	}
	if err := installUpdateArchive(ctx, tag, exe); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "已更新：%s\n", exe); err != nil {
		return err
	}
	return handleUpdatedProcesses(ctx, out, restart)
}

func resolveUpdateTarget(ctx context.Context, rc bool, wantVersion string, versionSet bool) (string, string, error) {
	trimmed := strings.TrimSpace(wantVersion)
	if rc {
		if versionSet && trimmed != "" && !strings.EqualFold(trimmed, "rc") {
			return "", "", fmt.Errorf("参数 --rc 不能与 --version %s 同时使用", wantVersion)
		}
		return "rc", "rc", nil
	}
	if versionSet && trimmed == "" {
		return "", "", fmt.Errorf("版本号不能为空")
	}
	if versionSet && strings.EqualFold(trimmed, "rc") {
		return "rc", "rc", nil
	}
	if versionSet && !strings.EqualFold(trimmed, "latest") {
		ver, err := parseUpdateVersion(trimmed)
		return "v" + ver, ver, err
	}
	var rel struct {
		TagName string `json:"tag_name"`
	}
	if err := fetchUpdate(ctx, strings.TrimRight(updateAPIBase, "/")+"/repos/"+updateRepo+"/releases/latest", "", &rel); err != nil {
		return "", "", fmt.Errorf("无法解析最新正式版：%w", err)
	}
	ver, err := parseUpdateVersion(rel.TagName)
	return "v" + ver, ver, err
}

func parseUpdateVersion(input string) (string, error) {
	ver := normalizeUpdateVersion(input)
	if ver == "" || strings.ContainsAny(ver, "/\\ \t") || strings.Contains(ver, "..") {
		return "", fmt.Errorf("非法版本号：%s", input)
	}
	return ver, nil
}

func normalizeUpdateVersion(input string) string {
	return strings.TrimPrefix(strings.TrimSpace(input), "v")
}
func updateVersionsEqual(a, b string) bool {
	return normalizeUpdateVersion(a) == normalizeUpdateVersion(b)
}

func updateArchiveName(tag, goos, goarch string) (string, error) {
	if goos != "darwin" && goos != "linux" && goos != "windows" {
		return "", fmt.Errorf("不支持的操作系统：%s", goos)
	}
	if goarch != "amd64" && goarch != "arm64" {
		return "", fmt.Errorf("不支持的 CPU 架构：%s", goarch)
	}
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	if tag == "rc" {
		return "hbots_rc_" + goos + "_" + goarch + ext, nil
	}
	ver, err := parseUpdateVersion(tag)
	return "hbots_" + ver + "_" + goos + "_" + goarch + ext, err
}

func installUpdateArchive(ctx context.Context, tag, dest string) error {
	name, err := updateArchiveName(tag, updateGOOS, updateGOARCH)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "hbots-update-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	root := "https://github.com/" + updateRepo + "/releases/download/" + tag
	if base := strings.TrimRight(updateDownloadBase, "/"); base != "" {
		root = base + "/" + tag
	}
	archivePath, checksumsPath := filepath.Join(tmp, name), filepath.Join(tmp, "checksums.txt")
	if err := fetchUpdate(ctx, root+"/"+name, archivePath, nil); err != nil {
		return err
	}
	if err := fetchUpdate(ctx, root+"/checksums.txt", checksumsPath, nil); err != nil {
		return err
	}
	if err := verifyUpdateChecksum(checksumsPath, name, archivePath); err != nil {
		return err
	}
	binName := "hbots"
	if updateGOOS == "windows" {
		binName = "hbots.exe"
	}
	extracted := filepath.Join(tmp, binName)
	if err := extractUpdateBinary(archivePath, binName, extracted); err != nil {
		return err
	}
	return replaceExecutable(dest, extracted)
}

func fetchUpdate(ctx context.Context, rawURL, dest string, jsonDest any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "hbots-update")
	if jsonDest != nil {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	resp, err := updateHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("请求失败：%s（%w）", rawURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("请求失败：%s（HTTP %d）", rawURL, resp.StatusCode)
	}
	if jsonDest != nil {
		return json.NewDecoder(resp.Body).Decode(jsonDest)
	}
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = io.Copy(f, resp.Body)
	return err
}

func verifyUpdateChecksum(checksumsPath, filename, archivePath string) error {
	data, err := os.ReadFile(checksumsPath)
	if err != nil {
		return err
	}
	expected := ""
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(strings.TrimSuffix(strings.TrimSpace(line), "\r"))
		if len(fields) >= 2 && strings.TrimPrefix(fields[1], "*") == filename {
			expected = strings.ToLower(fields[0])
			break
		}
	}
	body, err := os.ReadFile(archivePath)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	if actual := hex.EncodeToString(sum[:]); len(expected) != 64 || actual != expected {
		return fmt.Errorf("SHA256 校验失败（%s）：期望 %s，实际 %s", filename, expected, actual)
	}
	return nil
}

func extractUpdateBinary(archivePath, binName, dest string) error {
	copyBin := func(r io.Reader) error {
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return err
		}
		defer func() { _ = out.Close() }()
		_, err = io.Copy(out, r)
		return err
	}
	if strings.HasSuffix(archivePath, ".zip") {
		zr, err := zip.OpenReader(archivePath)
		if err != nil {
			return fmt.Errorf("解压归档失败：%w", err)
		}
		defer func() { _ = zr.Close() }()
		for _, f := range zr.File {
			if filepath.Base(f.Name) == binName && !f.FileInfo().IsDir() {
				rc, err := f.Open()
				if err != nil {
					return err
				}
				err = copyBin(rc)
				_ = rc.Close()
				return err
			}
		}
		return fmt.Errorf("归档中未找到可执行文件 %s", binName)
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("解压归档失败：%w", err)
	}
	defer func() { _ = gz.Close() }()
	for tr := tar.NewReader(gz); ; {
		hdr, err := tr.Next()
		if err == io.EOF {
			return fmt.Errorf("归档中未找到可执行文件 %s", binName)
		}
		if err != nil {
			return fmt.Errorf("解压归档失败：%w", err)
		}
		if filepath.Base(hdr.Name) == binName && hdr.Typeflag == tar.TypeReg {
			return copyBin(tr)
		}
	}
}

func replaceExecutable(dest, src string) error {
	in, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".hbots.tmp.")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, err = tmp.Write(in)
	if err == nil {
		err = tmp.Chmod(0o755)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dest); err == nil {
		return nil
	}
	backup := dest + ".old"
	_ = os.Remove(backup)
	if err := os.Rename(dest, backup); err != nil && !os.IsNotExist(err) {
		_ = os.Remove(tmpName)
		return fmt.Errorf("原子替换二进制失败：%w", err)
	}
	if err := os.Rename(tmpName, dest); err != nil {
		_ = os.Rename(backup, dest)
		_ = os.Remove(tmpName)
		return fmt.Errorf("原子替换二进制失败：%w", err)
	}
	_ = os.Remove(backup)
	return nil
}

func handleUpdatedProcesses(ctx context.Context, out io.Writer, restart bool) error {
	serverOn, _ := updateProbeServer()
	daemonOn, _ := updateProbeDaemon()
	if !serverOn && !daemonOn {
		return nil
	}
	if restart {
		if serverOn {
			if err := updateRestartServer(ctx); err != nil {
				return fmt.Errorf("重启 hbots server 失败：%w", err)
			}
			if _, err := fmt.Fprintln(out, "已重启 hbots server"); err != nil {
				return err
			}
		}
		if daemonOn {
			if err := updateRestartDaemon(ctx); err != nil {
				return fmt.Errorf("重启 hbots client daemon 失败：%w", err)
			}
			if _, err := fmt.Fprintln(out, "已重启 hbots client daemon"); err != nil {
				return err
			}
		}
		return nil
	}
	if _, err := fmt.Fprintln(out, "后台仍在运行旧进程，请执行："); err != nil {
		return err
	}
	if serverOn {
		if _, err := fmt.Fprintln(out, "  hbots server stop && hbots server start"); err != nil {
			return err
		}
	}
	if daemonOn {
		if _, err := fmt.Fprintln(out, "  hbots client daemon stop && hbots client daemon start"); err != nil {
			return err
		}
	}
	return nil
}

func probeLocalServer() (bool, error) {
	home, err := host.ResolveHome("")
	if err != nil {
		return false, err
	}
	st, err := host.Probe(context.Background(), home)
	return err == nil && (st.State == "running" || st.State == "starting"), err
}

func probeLocalDaemon() (bool, error) {
	sock, err := daemon.DefaultSocketPath()
	if err != nil {
		return false, err
	}
	state, _ := daemon.DefaultStatePath()
	st, err := daemon.Probe(context.Background(), sock, state, "")
	return err == nil && st.State == "running", err
}

func restartLocalServer(ctx context.Context) error {
	home, err := host.ResolveHome("")
	if err != nil {
		return err
	}
	if err := host.Halt(ctx, home); err != nil {
		return err
	}
	host.SetVersion(version)
	return host.Spawn(ctx, home, "")
}

func restartLocalDaemon(ctx context.Context) error {
	sock, err := daemon.DefaultSocketPath()
	if err != nil {
		return err
	}
	state, err := daemon.DefaultStatePath()
	if err != nil {
		return err
	}
	if err := daemon.Stop(ctx, sock); err != nil {
		return err
	}
	_, err = daemon.Spawn(ctx, daemon.SpawnOptions{SocketPath: sock, StatePath: state})
	return err
}
