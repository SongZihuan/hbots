#!/bin/sh
# hbots macOS / Linux 一键安装脚本（POSIX sh 兼容）
# 用法：
#   curl -fsSL https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.sh | sh -s -- --version v0.1.0
#   curl -fsSL https://raw.githubusercontent.com/SongZihuan/hbots/main/scripts/install.sh | sh -s -- --rc
# 说明：
#   设置 --base-url 或 HBOTS_BASE_URL 后，按 <base-url>/<tag>/<filename> 下载；
#   当版本为 latest 时，读取 <base-url>/latest 首行非空文本作为版本号（如 v0.1.0）。

set -eu

TMP_DIR=""
STAGED_BIN=""

err()  { printf '错误：%s\n' "$*" >&2; }
die()  { err "$*"; exit 1; }
info() { printf '%s\n' "$*"; }

cleanup() {
	if [ -n "${STAGED_BIN:-}" ] && [ -e "$STAGED_BIN" ]; then
		rm -f "$STAGED_BIN" >/dev/null 2>&1 || true
	fi
	if [ -n "${TMP_DIR:-}" ] && [ -d "$TMP_DIR" ]; then
		rm -rf "$TMP_DIR" >/dev/null 2>&1 || true
	fi
}

usage() {
	cat <<'EOF'
hbots 一键安装脚本（macOS / Linux）

用法：
  install.sh [选项]
  curl -fsSL <url>/install.sh | sh -s -- [选项]

选项：
  --version <vX.Y.Z|latest|rc>  指定版本（兼容 0.1.0 / v0.1.0 / rc，环境变量 HBOTS_VERSION，默认 latest）
  --rc                          安装最新滚动 rc 预发布版（等价于 --version rc）
  --install-dir <dir>           安装目录（环境变量 HBOTS_INSTALL_DIR，默认 $HOME/.local/bin）
  --repo <owner/repo>           GitHub 仓库（环境变量 HBOTS_REPO，默认 SongZihuan/hbots）
  --base-url <url>              下载根地址（环境变量 HBOTS_BASE_URL，用于镜像源或离线测试）
                                设置后按 <base-url>/<tag>/<filename> 下载；
                                版本为 latest 时读取 <base-url>/latest 首行文本解析标签；
                                版本为 rc 时从 <base-url>/rc 下载 hbots_rc_<os>_<arch>.tar.gz
  -h, --help                    显示本帮助并退出
EOF
}

detect_os() {
	_raw_os="$(uname -s 2>/dev/null || printf 'unknown')"
	case "$_raw_os" in
		Darwin) printf 'darwin' ;;
		Linux)  printf 'linux' ;;
		CYGWIN*|MINGW*|MSYS*|Windows_NT)
			die "当前平台为 Windows（${_raw_os}），请改用 PowerShell 脚本 scripts/install.ps1" ;;
		*)
			die "不支持的操作系统：${_raw_os}（仅支持 darwin / linux）" ;;
	esac
}

detect_arch() {
	_raw_arch="$(uname -m 2>/dev/null || printf 'unknown')"
	case "$_raw_arch" in
		x86_64|amd64)  printf 'amd64' ;;
		arm64|aarch64) printf 'arm64' ;;
		*) die "不支持的 CPU 架构：${_raw_arch}（仅支持 amd64 / arm64）" ;;
	esac
}

detect_downloader() {
	if command -v curl >/dev/null 2>&1; then
		printf 'curl'
	elif command -v wget >/dev/null 2>&1; then
		printf 'wget'
	else
		die "未找到可用的下载工具，请先安装 curl 或 wget"
	fi
}

download_file() {
	if [ "$DOWNLOADER" = "curl" ]; then
		curl -fsSL "$1" -o "$2" || die "下载失败：$1"
	else
		wget -q -O "$2" "$1" || die "下载失败：$1"
	fi
}

trim_line() { tr -d '\r' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//'; }

resolve_github_latest_redirect() {
	_url="https://github.com/${REPO}/releases/latest"
	_final=""
	if [ "$DOWNLOADER" = "curl" ]; then
		_final="$(curl -fsSL -o /dev/null -w '%{url_effective}' "$_url" 2>/dev/null || true)"
	else
		_headers="$(wget -qS --spider --max-redirect=0 "$_url" 2>&1 || true)"
		_final="$(printf '%s\n' "$_headers" | awk 'tolower($1) == "location:" { print $2 }' | tail -n 1 | trim_line)"
	fi
	case "$_final" in
		*/releases/tag/*)
			printf '%s' "${_final##*/releases/tag/}" | cut -d '?' -f 1 | cut -d '#' -f 1 | trim_line
			return 0 ;;
	esac
	return 1
}

resolve_github_latest_api() {
	_api="https://api.github.com/repos/${REPO}/releases/latest"
	if [ "$DOWNLOADER" = "curl" ]; then
		_body="$(curl -fsSL -H 'Accept: application/vnd.github+json' "$_api" 2>/dev/null || true)"
	else
		_body="$(wget -q -O - --header='Accept: application/vnd.github+json' "$_api" 2>/dev/null || true)"
	fi
	[ -n "$_body" ] || return 1
	printf '%s\n' "$_body" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1 | trim_line
}

resolve_latest_tag() {
	if [ -n "$BASE_URL" ]; then
		download_file "${BASE_URL}/latest" "${TMP_DIR}/latest"
		_tag="$(awk 'NF { print; exit }' "${TMP_DIR}/latest" | trim_line)"
		[ -n "$_tag" ] || die "无法从 ${BASE_URL}/latest 解析出有效版本号"
		printf '%s' "$_tag"
		return 0
	fi
	_tag="$(resolve_github_latest_redirect || true)"
	if [ -n "$_tag" ]; then printf '%s' "$_tag"; return 0; fi
	_tag="$(resolve_github_latest_api || true)"
	if [ -n "$_tag" ]; then printf '%s' "$_tag"; return 0; fi
	die "无法解析 ${REPO} 的最新 Release 版本，请检查网络或通过 --version 指定版本"
}

normalize_version() {
	_input="$(printf '%s' "$1" | trim_line)"
	case "$_input" in
		v*) _ver="${_input#v}" ;;
		*)  _ver="$_input" ;;
	esac
	[ -n "$_ver" ] || die "版本号不能为空"
	case "$_ver" in
		*/*|*..*|*[[:space:]]*) die "非法版本号：${_input}" ;;
	esac
	printf '%s' "$_ver"
}

compute_sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{ print tolower($1) }'
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk '{ print tolower($1) }'
	else
		die "未找到 SHA256 校验工具，请先安装 sha256sum 或 shasum"
	fi
}

verify_checksum() {
	_checksums="$1"
	_filename="$2"
	_archive="$3"
	_expected="$(awk -v target="$_filename" '{
		sub(/\r$/, "")
		if (NF < 2) next
		file = $2; sub(/^\*/, "", file)
		if (file == target) { print tolower($1); exit }
	}' "$_checksums")"
	[ -n "$_expected" ] || die "校验文件 checksums.txt 中未找到产物条目：${_filename}"
	printf '%s\n' "$_expected" | grep -Eq '^[0-9a-f]{64}$' || \
		die "checksums.txt 中 ${_filename} 的校验和格式无效：${_expected}"
	_actual="$(compute_sha256 "$_archive")"
	[ "$_actual" = "$_expected" ] || \
		die "SHA256 校验失败（${_filename}）：期望 ${_expected}，实际 ${_actual}"
}

print_path_hint() {
	_dir="${1%/}"
	case ":${PATH:-}:" in
		*:"$_dir":*) return 0 ;;
	esac
	info ""
	info "提示：安装目录 ${_dir} 当前不在 PATH 中。"
	info "请将下面一行添加到 ~/.zshrc 或 ~/.bashrc，然后重新加载终端："
	info "  export PATH=\"${_dir}:\$PATH\""
}

parse_args() {
	VERSION_INPUT="${HBOTS_VERSION:-latest}"
	INSTALL_DIR="${HBOTS_INSTALL_DIR:-${HOME:-}/.local/bin}"
	REPO="${HBOTS_REPO:-SongZihuan/hbots}"
	BASE_URL="${HBOTS_BASE_URL:-}"
	RC_FLAG=0
	VERSION_FLAG=0
	while [ "$#" -gt 0 ]; do
		case "$1" in
			--version)     [ "$#" -ge 2 ] || die "参数 --version 缺少取值"; VERSION_INPUT="$2"; VERSION_FLAG=1; shift 2 ;;
			--version=*)   VERSION_INPUT="${1#--version=}"; VERSION_FLAG=1; shift ;;
			--rc)          RC_FLAG=1; shift ;;
			--install-dir) [ "$#" -ge 2 ] || die "参数 --install-dir 缺少取值"; INSTALL_DIR="$2"; shift 2 ;;
			--install-dir=*) INSTALL_DIR="${1#--install-dir=}"; shift ;;
			--repo)        [ "$#" -ge 2 ] || die "参数 --repo 缺少取值"; REPO="$2"; shift 2 ;;
			--repo=*)      REPO="${1#--repo=}"; shift ;;
			--base-url)    [ "$#" -ge 2 ] || die "参数 --base-url 缺少取值"; BASE_URL="$2"; shift 2 ;;
			--base-url=*)  BASE_URL="${1#--base-url=}"; shift ;;
			-h|--help)     usage; exit 0 ;;
			*)             die "未知参数：${1}（使用 --help 查看用法）" ;;
		esac
	done
	if [ "$RC_FLAG" -eq 1 ]; then
		if [ "$VERSION_FLAG" -eq 1 ] && [ "$(printf '%s' "$VERSION_INPUT" | trim_line)" != "rc" ]; then
			die "参数 --rc 不能与 --version ${VERSION_INPUT} 同时使用"
		fi
		VERSION_INPUT="rc"
	fi
}

main() {
	parse_args "$@"
	[ -n "$INSTALL_DIR" ] || die "安装目录不能为空，请通过 --install-dir 或 HBOTS_INSTALL_DIR 指定"
	[ -n "$REPO" ] || die "仓库地址不能为空"
	BASE_URL="${BASE_URL%/}"

	OS="$(detect_os)"
	ARCH="$(detect_arch)"
	DOWNLOADER="$(detect_downloader)"

	trap cleanup EXIT
	trap 'exit 129' HUP
	trap 'exit 130' INT
	trap 'exit 143' TERM
	TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/hbots-install.XXXXXX")"

	VERSION_TRIMMED="$(printf '%s' "$VERSION_INPUT" | trim_line)"
	if [ "$VERSION_TRIMMED" = "rc" ]; then
		TAG="rc"
		ARCHIVE_NAME="hbots_rc_${OS}_${ARCH}.tar.gz"
	else
		if [ "$VERSION_TRIMMED" = "latest" ]; then
			RAW_TAG="$(resolve_latest_tag)"
		else
			RAW_TAG="$VERSION_TRIMMED"
		fi
		VERSION="$(normalize_version "$RAW_TAG")"
		TAG="v${VERSION}"
		ARCHIVE_NAME="hbots_${VERSION}_${OS}_${ARCH}.tar.gz"
	fi
	if [ -n "$BASE_URL" ]; then
		DOWNLOAD_ROOT="${BASE_URL}/${TAG}"
	else
		DOWNLOAD_ROOT="https://github.com/${REPO}/releases/download/${TAG}"
	fi

	ARCHIVE_PATH="${TMP_DIR}/${ARCHIVE_NAME}"
	CHECKSUMS_PATH="${TMP_DIR}/checksums.txt"

	info "正在下载 hbots ${TAG}（${OS}/${ARCH}）..."
	download_file "${DOWNLOAD_ROOT}/${ARCHIVE_NAME}" "$ARCHIVE_PATH"
	download_file "${DOWNLOAD_ROOT}/checksums.txt" "$CHECKSUMS_PATH"

	info "正在校验 SHA256..."
	verify_checksum "$CHECKSUMS_PATH" "$ARCHIVE_NAME" "$ARCHIVE_PATH"

	EXTRACT_DIR="${TMP_DIR}/extract"
	mkdir -p "$EXTRACT_DIR"
	tar -xzf "$ARCHIVE_PATH" -C "$EXTRACT_DIR" || die "解压归档失败：${ARCHIVE_NAME}"
	[ -f "${EXTRACT_DIR}/hbots" ] || die "归档中未找到可执行文件 hbots"

	mkdir -p "$INSTALL_DIR" || die "无法创建安装目录：${INSTALL_DIR}"
	STAGED_BIN="$(mktemp "${INSTALL_DIR}/.hbots.tmp.XXXXXX")"
	cp "${EXTRACT_DIR}/hbots" "$STAGED_BIN" || die "写入临时文件失败：${STAGED_BIN}"
	chmod 0755 "$STAGED_BIN" || die "设置可执行权限失败：${STAGED_BIN}"
	mv -f "$STAGED_BIN" "${INSTALL_DIR}/hbots" || die "原子替换二进制失败：${INSTALL_DIR}/hbots"
	STAGED_BIN=""

	TARGET_BIN="${INSTALL_DIR}/hbots"
	INSTALLED_VER="$("$TARGET_BIN" version 2>&1)" || die "安装后执行核验失败：${INSTALLED_VER}"
	info "安装成功：${TARGET_BIN}"
	info "当前版本：${INSTALLED_VER}"
	print_path_hint "$INSTALL_DIR"
}

main "$@"
