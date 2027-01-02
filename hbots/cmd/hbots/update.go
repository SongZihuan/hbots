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
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// updateRepo 指定自更新检查与下载归档使用的 GitHub 仓库。
const updateRepo = "SongZihuan/hbots"

// 供自更新单元测试覆写的包级接缝变量。
var (
	updateAPIBase, updateDownloadBase        = "https://api.github.com", ""
	updateGOOS, updateGOARCH                 = runtime.GOOS, runtime.GOARCH
	updateHTTPClient                         = &http.Client{Timeout: 60 * time.Second}
	updateExecutable                         = os.Executable
	updateProbeServer, updateProbeDaemon     = probeLocalServer, probeLocalDaemon
	updateRestartServer, updateRestartDaemon = restartLocalServer, restartLocalDaemon
	updateServerHome, updateDaemonSocket     = "", ""
	updateDaemonState                        = ""
)

// newUpdateCmd 构造 `hbots update` 子命令。
func newUpdateCmd() *cobra.Command {
	var check, rc, restart bool
	var wantVersion, home, socketPath, statePath string
	cmd := &cobra.Command{Use: "update", Short: "从 GitHub Releases 检查并升级 hbots 二进制", Args: cobra.NoArgs,
		Long: "从 SongZihuan/hbots 公开 Release 下载当前系统与架构归档，校验 checksums.txt 的 SHA256 后原子替换当前可执行文件。不会改写或删除 ~/.hbots/ 下的配置、数据与密钥。\n\n默认安装最新正式版（/releases/latest，跳过 Pre-release）。--rc 安装滚动 rc 预发布；--version 安装指定版本（兼容 0.1.0 与 v0.1.0）。--check 只打印当前版本与目标版本。替换后默认仅提示重启命令；--restart 才会重启已在运行的后台进程。探测 server / daemon 时默认使用 ~/.hbots/server、~/.hbots/daemon.sock 与 ~/.hbots/daemon-state.json，可用 --home / --socket / --state-file 覆盖。",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			updateServerHome, updateDaemonSocket, updateDaemonState = home, socketPath, statePath
			return runUpdate(ctx, cmd.OutOrStdout(), check, rc, restart, wantVersion, cmd.Flags().Changed("version"))
		}}
	cmd.Flags().BoolVar(&check, "check", false, "只检查并打印当前版本与目标版本，不下载、不解压、不替换")
	cmd.Flags().BoolVar(&rc, "rc", false, "安装最新滚动 rc 预发布（标签 rc）")
	cmd.Flags().StringVar(&wantVersion, "version", "", "安装指定版本（兼容 0.1.0 与 v0.1.0）")
	cmd.Flags().BoolVar(&restart, "restart", false, "替换成功后平滑重启正在运行的 hbots server 与 hbots client daemon")
	cmd.Flags().StringVar(&home, "home", "", "探测/重启 server 使用的数据目录（默认 ~/.hbots/server）")
	cmd.Flags().StringVar(&socketPath, "socket", "", "探测/重启 daemon 使用的控制 Socket 路径（默认 ~/.hbots/daemon.sock）")
	cmd.Flags().StringVar(&statePath, "state-file", "", "探测/重启 daemon 使用的游标状态文件路径（默认 ~/.hbots/daemon-state.json）")
	return cmd
}

// runUpdate 执行目标版本解析、下载校验、原子替换以及可选的进程重启。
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

// resolveUpdateTarget 解析待安装的 Release 标签与展示版本号。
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

// parseUpdateVersion 校验并归一化版本号字符串，防止路径穿越字符。
func parseUpdateVersion(input string) (string, error) {
	ver := normalizeUpdateVersion(input)
	if ver == "" || strings.ContainsAny(ver, "/\\ \t") || strings.Contains(ver, "..") {
		return "", fmt.Errorf("非法版本号：%s", input)
	}
	return ver, nil
}

// normalizeUpdateVersion 去除首尾空白与可选的前导 v。
func normalizeUpdateVersion(input string) string {
	return strings.TrimPrefix(strings.TrimSpace(input), "v")
}

// updateVersionsEqual 忽略前导 v 比较两个版本号是否相同。
func updateVersionsEqual(a, b string) bool {
	return normalizeUpdateVersion(a) == normalizeUpdateVersion(b)
}

// updateArchiveName 根据标签、操作系统与架构生成 Release 归档文件名。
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

// installUpdateArchive 下载 Release 归档与校验文件，验证 SHA256 后解压并原子替换目标二进制。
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

// fetchUpdate 发起 HTTP GET 请求并将响应解码为 JSON 或写入目标文件。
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

// verifyUpdateChecksum 使用 checksums.txt 中的 SHA256 摘要校验归档文件完整性。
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

// extractUpdateBinary 从 tar.gz 或 zip 归档中提取目标可执行文件。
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

// replaceExecutable 以临时文件加原子重命名方式替换目标可执行文件。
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
	cleanupUpdateBackups(dest)
	if err := os.Rename(tmpName, dest); err == nil {
		return nil
	}
	backup := dest + ".old." + strconv.FormatInt(time.Now().UnixNano(), 10) + "-" + strconv.Itoa(os.Getpid())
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
	cleanupUpdateBackups(dest)
	return nil
}

// cleanupUpdateBackups 尝试清理同目录下残留的 .old* 备份文件。
func cleanupUpdateBackups(dest string) {
	matches, err := filepath.Glob(dest + ".old*")
	if err != nil {
		return
	}
	for _, path := range matches {
		_ = os.Remove(path)
	}
}
