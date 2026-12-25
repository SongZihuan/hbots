#!/bin/sh
# hbots 安装脚本离线回归测试（POSIX sh 兼容）

set -eu

SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
INSTALL_SH="${SCRIPT_DIR}/install.sh"
INSTALL_PS1="${SCRIPT_DIR}/install.ps1"
SELF_SH="${SCRIPT_DIR}/install_test.sh"

PASS_COUNT=0
FAIL_COUNT=0
SKIP_COUNT=0
TEST_TMP=""
SERVER_PID=""

cleanup() {
	if [ -n "${SERVER_PID:-}" ]; then
		kill "$SERVER_PID" >/dev/null 2>&1 || true
		wait "$SERVER_PID" >/dev/null 2>&1 || true
	fi
	if [ -n "${TEST_TMP:-}" ] && [ -d "$TEST_TMP" ]; then
		rm -rf "$TEST_TMP" >/dev/null 2>&1 || true
	fi
}

pass() {
	PASS_COUNT=$((PASS_COUNT + 1))
	printf '[PASS] %s\n' "$1"
}

fail() {
	FAIL_COUNT=$((FAIL_COUNT + 1))
	printf '[FAIL] %s\n' "$1" >&2
	if [ "$#" -ge 2 ]; then
		printf '       %s\n' "$2" >&2
	fi
}

skip() {
	SKIP_COUNT=$((SKIP_COUNT + 1))
	printf '[SKIP] %s\n' "$1"
}

detect_os() {
	case "$(uname -s)" in
		Darwin) printf 'darwin' ;;
		Linux)  printf 'linux' ;;
		*)      printf 'unsupported' ;;
	esac
}

detect_arch() {
	case "$(uname -m)" in
		x86_64|amd64)  printf 'amd64' ;;
		arm64|aarch64) printf 'arm64' ;;
		*)             printf 'unsupported' ;;
	esac
}

sha256_file() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{ print $1 }'
	else
		shasum -a 256 "$1" | awk '{ print $1 }'
	fi
}

start_server() {
	_root="$1"
	if ! command -v python3 >/dev/null 2>&1; then
		BASE_URL="file://${_root}"
		return 0
	fi
	_port_file="${TEST_TMP}/server.port"
	python3 - "$_root" "$_port_file" <<'PY' >/dev/null 2>&1 &
import functools, http.server, os, socketserver, sys
root, port_file = sys.argv[1], sys.argv[2]
handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=root)
class QuietServer(socketserver.ThreadingMixIn, socketserver.TCPServer):
    allow_reuse_address = True
    daemon_threads = True
    def handle_error(self, request, client_address):
        pass
httpd = QuietServer(("127.0.0.1", 0), handler)
port = httpd.server_address[1]
with open(port_file + ".tmp", "w", encoding="utf-8") as f:
    f.write(str(port))
os.replace(port_file + ".tmp", port_file)
httpd.serve_forever()
PY
	SERVER_PID="$!"
	_i=0
	while [ ! -s "$_port_file" ] && [ "$_i" -lt 50 ]; do
		sleep 0.1
		_i=$((_i + 1))
	done
	if [ ! -s "$_port_file" ]; then
		fail "启动本地 HTTP 服务失败"
		exit 1
	fi
	_port="$(cat "$_port_file")"
	BASE_URL="http://127.0.0.1:${_port}"
}

build_fixtures() {
	_os="$1"
	_arch="$2"
	ARCHIVE_NAME="hbots_0.1.0_${_os}_${_arch}.tar.gz"
	RC_ARCHIVE_NAME="hbots_rc_${_os}_${_arch}.tar.gz"
	RC_VERSION="0.1.0-rc+abc1234"
	WWW_DIR="${TEST_TMP}/www"
	PKG_DIR="${TEST_TMP}/pkg"
	PKG_RC_DIR="${TEST_TMP}/pkg-rc"
	mkdir -p "$PKG_DIR" "$PKG_RC_DIR" "${WWW_DIR}/v0.1.0" \
		"${WWW_DIR}/rc" \
		"${WWW_DIR}/tampered-archive/v0.1.0" \
		"${WWW_DIR}/tampered-rc/rc" \
		"${WWW_DIR}/tampered-checksum/v0.1.0" \
		"${WWW_DIR}/missing-entry/v0.1.0"

	cat >"${PKG_DIR}/hbots" <<'EOF'
#!/bin/sh
if [ "${1:-}" = "version" ]; then
	echo "0.1.0"
	exit 0
fi
echo "mock hbots"
EOF
	chmod 0755 "${PKG_DIR}/hbots"
	printf '# hbots mock\n' >"${PKG_DIR}/README.md"

	tar -czf "${WWW_DIR}/v0.1.0/${ARCHIVE_NAME}" -C "$PKG_DIR" hbots README.md
	REAL_HASH="$(sha256_file "${WWW_DIR}/v0.1.0/${ARCHIVE_NAME}")"
	printf '%s  %s\n' "$REAL_HASH" "$ARCHIVE_NAME" >"${WWW_DIR}/v0.1.0/checksums.txt"
	printf 'v0.1.0\n' >"${WWW_DIR}/latest"

	# 滚动 rc 预发布夹具
	cat >"${PKG_RC_DIR}/hbots" <<EOF
#!/bin/sh
if [ "\${1:-}" = "version" ]; then
	echo "${RC_VERSION}"
	exit 0
fi
echo "mock hbots rc"
EOF
	chmod 0755 "${PKG_RC_DIR}/hbots"
	printf '# hbots rc mock\n' >"${PKG_RC_DIR}/README.md"
	tar -czf "${WWW_DIR}/rc/${RC_ARCHIVE_NAME}" -C "$PKG_RC_DIR" hbots README.md
	RC_REAL_HASH="$(sha256_file "${WWW_DIR}/rc/${RC_ARCHIVE_NAME}")"
	printf '%s  %s\n' "$RC_REAL_HASH" "$RC_ARCHIVE_NAME" >"${WWW_DIR}/rc/checksums.txt"

	# 篡改 rc 归档
	cp "${WWW_DIR}/rc/checksums.txt" "${WWW_DIR}/tampered-rc/rc/checksums.txt"
	cp "${WWW_DIR}/rc/${RC_ARCHIVE_NAME}" "${WWW_DIR}/tampered-rc/rc/${RC_ARCHIVE_NAME}"
	printf 'tampered' >>"${WWW_DIR}/tampered-rc/rc/${RC_ARCHIVE_NAME}"

	# 篡改归档：归档内容与 checksums.txt 不一致
	cp "${WWW_DIR}/v0.1.0/checksums.txt" "${WWW_DIR}/tampered-archive/v0.1.0/checksums.txt"
	cp "${WWW_DIR}/v0.1.0/${ARCHIVE_NAME}" "${WWW_DIR}/tampered-archive/v0.1.0/${ARCHIVE_NAME}"
	printf 'tampered' >>"${WWW_DIR}/tampered-archive/v0.1.0/${ARCHIVE_NAME}"

	# 篡改校验和：checksums.txt 哈希被修改
	cp "${WWW_DIR}/v0.1.0/${ARCHIVE_NAME}" "${WWW_DIR}/tampered-checksum/v0.1.0/${ARCHIVE_NAME}"
	printf '0000000000000000000000000000000000000000000000000000000000000000  %s\n' "$ARCHIVE_NAME" \
		>"${WWW_DIR}/tampered-checksum/v0.1.0/checksums.txt"

	# 缺失对应条目
	cp "${WWW_DIR}/v0.1.0/${ARCHIVE_NAME}" "${WWW_DIR}/missing-entry/v0.1.0/${ARCHIVE_NAME}"
	printf '%s  other_file.tar.gz\n' "$REAL_HASH" >"${WWW_DIR}/missing-entry/v0.1.0/checksums.txt"
}

check_syntax() {
	if sh -n "$INSTALL_SH"; then
		pass "sh -n install.sh"
	else
		fail "sh -n install.sh"
	fi
	if sh -n "$SELF_SH"; then
		pass "sh -n install_test.sh"
	else
		fail "sh -n install_test.sh"
	fi
	if command -v pwsh >/dev/null 2>&1; then
		if pwsh -NoProfile -NonInteractive -Command "\$e=\$null; [void][System.Management.Automation.Language.Parser]::ParseFile('$INSTALL_PS1', [ref]\$null, [ref]\$e); if (\$e.Count -gt 0) { \$e | ForEach-Object { Write-Error \$_.Message }; exit 1 }"; then
			pass "pwsh 语法检查 install.ps1"
		else
			fail "pwsh 语法检查 install.ps1"
		fi
	else
		skip "pwsh 不可用，跳过 install.ps1 语法解析检查"
	fi
}

check_ps1_no_bom() {
	if [ ! -s "$INSTALL_PS1" ]; then
		fail "install.ps1 无 UTF-8 BOM" "文件不存在或为空"
		return
	fi
	_bom_hex="$(head -c 3 "$INSTALL_PS1" | od -An -tx1 | tr -d ' \n\r\t')"
	if [ "$_bom_hex" = "efbbbf" ]; then
		fail "install.ps1 无 UTF-8 BOM" "检测到文件头为 UTF-8 BOM（ef bb bf）"
	else
		pass "install.ps1 无 UTF-8 BOM"
	fi
}

check_ps1_ascii_only() {
	if [ ! -s "$INSTALL_PS1" ]; then
		fail "install.ps1 为纯 ASCII" "文件不存在或为空"
		return
	fi
	# 删除所有 ASCII 字节（0x00-0x7F），若仍有剩余则说明含非 ASCII 字节；LC_ALL=C 保证与 locale 无关
	_non_ascii="$(LC_ALL=C tr -d '\000-\177' <"$INSTALL_PS1" | wc -c | tr -d ' \n\r\t')"
	if [ "$_non_ascii" != "0" ]; then
		_first="$(LC_ALL=C grep -n '[^ -~	]' "$INSTALL_PS1" | LC_ALL=C grep -n -v '^$' | head -n 1)"
		fail "install.ps1 为纯 ASCII" "检测到 ${_non_ascii} 个非 ASCII 字节（Windows PowerShell 5.1 本地执行会乱码），首个可疑行：${_first}"
	else
		pass "install.ps1 为纯 ASCII"
	fi
}

check_ps1_rc_support() {
	if ! grep -Fq '[switch]$RC' "$INSTALL_PS1"; then
		fail "install.ps1 包含 -RC 参数定义" "未找到 [switch]\$RC"
		return
	fi
	if ! grep -Fq 'hbots_rc_windows_' "$INSTALL_PS1"; then
		fail "install.ps1 包含 rc 归档命名模板" "未找到 hbots_rc_windows_"
		return
	fi
	if ! grep -Fq '  -RC ' "$INSTALL_PS1" || ! grep -Fq 'vX.Y.Z|latest|rc' "$INSTALL_PS1"; then
		fail "install.ps1 帮助说明包含 -RC 与 rc" "未找到预期帮助文本"
		return
	fi
	if ! grep -Fq '$versionTrimmed -ieq '\''rc'\''' "$INSTALL_PS1"; then
		fail "install.ps1 支持 -Version rc 分支" "未找到 rc 分支判断"
		return
	fi
	pass "install.ps1 静态检查包含 -RC 与 -Version rc 支持"

	if command -v pwsh >/dev/null 2>&1; then
		if pwsh -NoProfile -NonInteractive -File "$INSTALL_PS1" -Help >"${TEST_TMP}/ps1-help.out" 2>&1 \
			&& grep -Fq -- '-RC' "${TEST_TMP}/ps1-help.out" \
			&& grep -Fq 'rc' "${TEST_TMP}/ps1-help.out"; then
			pass "pwsh -Help 输出包含 -RC 与 rc"
		else
			fail "pwsh -Help 输出包含 -RC 与 rc" "$(cat "${TEST_TMP}/ps1-help.out" 2>/dev/null || true)"
		fi
	else
		skip "pwsh 不可用，跳过 install.ps1 -Help 运行检查"
	fi
}

run_case_signal_term_exits() {
	_mock_bin="${TEST_TMP}/mock-bin-term"
	_log="${TEST_TMP}/mock-curl-term.log"
	_tmpdir_file="${TEST_TMP}/mock-curl-tmpdir.txt"
	_dir="${TEST_TMP}/term-install-dir"
	mkdir -p "$_mock_bin"
	cat >"${_mock_bin}/curl" <<'EOF'
#!/bin/sh
_out=""
while [ "$#" -gt 0 ]; do
	if [ "$1" = "-o" ] && [ "$#" -ge 2 ]; then
		_out="$2"
		shift 2
	else
		shift
	fi
done
printf 'called\n' >>"$MOCK_CURL_LOG"
if [ -n "$_out" ]; then
	dirname "$_out" >"$MOCK_CURL_TMPDIR_FILE"
	: >"$_out"
fi
kill -TERM "$PPID"
exit 0
EOF
	chmod 0755 "${_mock_bin}/curl"

	_rc=0
	PATH="${_mock_bin}:${PATH}" MOCK_CURL_LOG="$_log" MOCK_CURL_TMPDIR_FILE="$_tmpdir_file" \
		sh "$INSTALL_SH" --version v0.1.0 --base-url "$BASE_URL" --install-dir "$_dir" >"${TEST_TMP}/term.out" 2>&1 || _rc=$?

	if [ "$_rc" -ne 143 ]; then
		fail "收到 TERM 信号时立即退出并清理临时目录" "期望退出码 143，实际 ${_rc}"
		return
	fi
	_calls=0
	if [ -f "$_log" ]; then
		_calls="$(wc -l <"$_log" | tr -d '[:space:]')"
	fi
	if [ "$_calls" != "1" ]; then
		fail "收到 TERM 信号时立即退出并清理临时目录" "期望 curl 仅被调用 1 次，实际 ${_calls}"
		return
	fi
	_install_tmp=""
	if [ -f "$_tmpdir_file" ]; then
		_install_tmp="$(cat "$_tmpdir_file")"
	fi
	if [ -z "$_install_tmp" ] || [ -e "$_install_tmp" ]; then
		fail "收到 TERM 信号时立即退出并清理临时目录" "临时目录未清理：${_install_tmp}"
		return
	fi
	if [ -e "$_dir" ]; then
		fail "收到 TERM 信号时立即退出并清理临时目录" "不应创建目标目录：${_dir}"
		return
	fi
	pass "收到 TERM 信号时立即退出并清理临时目录"
}

run_case_help_and_unknown() {
	if sh "$INSTALL_SH" --help >"${TEST_TMP}/help.out" 2>&1 \
		&& grep -q '用法' "${TEST_TMP}/help.out" \
		&& grep -Fq -- '--rc' "${TEST_TMP}/help.out" \
		&& grep -Fq 'vX.Y.Z|latest|rc' "${TEST_TMP}/help.out"; then
		pass "--help 退出 0 并输出包含 --rc / rc 的中文用法"
	else
		fail "--help 行为不符合预期"
	fi
	if sh "$INSTALL_SH" --unknown-flag >"${TEST_TMP}/unk.out" 2>&1; then
		fail "未知参数应返回非 0"
	else
		pass "未知参数返回非 0"
	fi
}

run_case_install_default() {
	_dir="${TEST_TMP}/install-default"
	if ! env -u HBOTS_VERSION sh "$INSTALL_SH" --base-url "$BASE_URL" --install-dir "$_dir" >"${TEST_TMP}/default.out" 2>&1; then
		fail "默认安装不受 rc 影响（仍安装 latest 正式版）" "$(cat "${TEST_TMP}/default.out")"
		return
	fi
	_out="$("${_dir}/hbots" version)"
	if [ "$_out" != "0.1.0" ]; then
		fail "默认安装不受 rc 影响（仍安装 latest 正式版）" "期望 0.1.0，实际 ${_out}"
		return
	fi
	pass "默认安装不受 rc 影响（仍安装 latest 正式版）"
}

run_case_install_rc() {
	_name="$1"
	_dir="$2"
	shift 2
	if ! "$@" --base-url "$BASE_URL" --install-dir "$_dir" >"${TEST_TMP}/rc.out" 2>&1; then
		fail "$_name" "$(cat "${TEST_TMP}/rc.out")"
		return
	fi
	_bin="${_dir}/hbots"
	if [ ! -x "$_bin" ]; then
		fail "$_name" "安装文件不存在或不可执行：${_bin}"
		return
	fi
	_mode="$(ls -l "$_bin" | awk '{ print substr($1, 1, 10) }')"
	if [ "$_mode" != "-rwxr-xr-x" ]; then
		fail "$_name" "文件权限非 0755：${_mode}"
		return
	fi
	_out="$("$_bin" version)"
	if [ "$_out" != "$RC_VERSION" ]; then
		fail "$_name" "hbots version 输出错误：期望 ${RC_VERSION}，实际 ${_out}"
		return
	fi
	pass "$_name"
}

run_case_rc_errors() {
	_conflict_dir="${TEST_TMP}/rc-conflict"
	if sh "$INSTALL_SH" --rc --version v0.1.0 --base-url "$BASE_URL" --install-dir "$_conflict_dir" >"${TEST_TMP}/rc-conflict.out" 2>&1; then
		fail "--rc 与 --version v0.1.0 冲突应返回非 0" "预期失败但返回 0"
	elif [ -e "$_conflict_dir" ]; then
		fail "--rc 与 --version v0.1.0 冲突应返回非 0" "失败时不应创建目标目录：${_conflict_dir}"
	else
		pass "--rc 与 --version v0.1.0 冲突返回非 0 且不创建目标目录"
	fi

	_bad_rc_dir="${TEST_TMP}/bad-rc-dir"
	if sh "$INSTALL_SH" --rc --base-url "${BASE_URL}/tampered-rc" --install-dir "$_bad_rc_dir" >"${TEST_TMP}/bad-rc.out" 2>&1; then
		fail "篡改 rc 归档失败且不创建目标目录" "预期失败但返回 0"
	elif [ -e "$_bad_rc_dir" ]; then
		fail "篡改 rc 归档失败且不创建目标目录" "失败时不应创建目标目录：${_bad_rc_dir}"
	else
		pass "篡改 rc 归档失败且不创建目标目录"
	fi
}

run_case_install_ok() {
	_name="$1"
	_ver="$2"
	_dir="$3"
	if ! sh "$INSTALL_SH" --version "$_ver" --base-url "$BASE_URL" --install-dir "$_dir" >"${TEST_TMP}/ok.out" 2>&1; then
		fail "$_name" "$(cat "${TEST_TMP}/ok.out")"
		return
	fi
	_bin="${_dir}/hbots"
	if [ ! -x "$_bin" ]; then
		fail "$_name" "安装文件不存在或不可执行：${_bin}"
		return
	fi
	_mode="$(ls -l "$_bin" | awk '{ print substr($1, 1, 10) }')"
	if [ "$_mode" != "-rwxr-xr-x" ]; then
		fail "$_name" "文件权限非 0755：${_mode}"
		return
	fi
	_out="$("$_bin" version)"
	if [ "$_out" != "0.1.0" ]; then
		fail "$_name" "hbots version 输出错误：${_out}"
		return
	fi
	pass "$_name"
}

run_case_fail_clean() {
	_name="$1"
	_base="$2"
	_dir="$3"
	if sh "$INSTALL_SH" --version v0.1.0 --base-url "$_base" --install-dir "$_dir" >"${TEST_TMP}/fail.out" 2>&1; then
		fail "$_name" "预期失败但返回 0"
		return
	fi
	if [ -e "$_dir" ]; then
		fail "$_name" "失败时不应创建目标目录：${_dir}"
		return
	fi
	pass "$_name"
}

run_case_fail_preserve_existing() {
	_dir="${TEST_TMP}/existing-bin"
	mkdir -p "$_dir"
	printf '#!/bin/sh\necho old-version\n' >"${_dir}/hbots"
	chmod 0755 "${_dir}/hbots"

	if sh "$INSTALL_SH" --version v0.1.0 --base-url "${BASE_URL}/tampered-checksum" --install-dir "$_dir" >"${TEST_TMP}/old.out" 2>&1; then
		fail "篡改校验和应失败且保留旧文件" "预期失败但返回 0"
		return
	fi
	_out="$("${_dir}/hbots")"
	if [ "$_out" != "old-version" ]; then
		fail "篡改校验和应失败且保留旧文件" "旧文件被破坏：${_out}"
		return
	fi
	_leftover="$(ls -A "$_dir")"
	if [ "$_leftover" != "hbots" ]; then
		fail "篡改校验和应失败且保留旧文件" "目录出现残留文件：${_leftover}"
		return
	fi
	pass "篡改校验和失败且保留已有旧文件无残留"
}

main() {
	OS="$(detect_os)"
	ARCH="$(detect_arch)"
	if [ "$OS" = "unsupported" ] || [ "$ARCH" = "unsupported" ]; then
		skip "当前平台不支持运行 install.sh 回归测试"
		exit 0
	fi

	trap cleanup EXIT
	trap 'exit 129' HUP
	trap 'exit 130' INT
	trap 'exit 143' TERM
	TEST_TMP="$(mktemp -d "${TMPDIR:-/tmp}/hbots-install-test.XXXXXX")"

	check_syntax
	check_ps1_no_bom
	check_ps1_ascii_only
	check_ps1_rc_support
	build_fixtures "$OS" "$ARCH"
	start_server "$WWW_DIR"

	run_case_help_and_unknown
	run_case_install_default
	run_case_install_ok "正常安装（--version v0.1.0，权限 755）" "v0.1.0" "${TEST_TMP}/install-v"
	run_case_install_ok "正常安装（--version 0.1.0 无前导 v）" "0.1.0" "${TEST_TMP}/install-nov"
	run_case_install_ok "正常安装（latest + --base-url）" "latest" "${TEST_TMP}/install-latest"
	run_case_install_rc "正常安装（--rc，权限 755）" "${TEST_TMP}/install-rc-flag" sh "$INSTALL_SH" --rc
	run_case_install_rc "正常安装（--version rc）" "${TEST_TMP}/install-rc-ver" sh "$INSTALL_SH" --version rc
	run_case_install_rc "正常安装（--rc 覆盖 HBOTS_VERSION=v0.1.0）" "${TEST_TMP}/install-rc-override" env HBOTS_VERSION=v0.1.0 sh "$INSTALL_SH" --rc
	run_case_rc_errors
	run_case_fail_clean "篡改归档失败且不创建目标目录" "${BASE_URL}/tampered-archive" "${TEST_TMP}/bad-archive-dir"
	run_case_fail_preserve_existing
	run_case_fail_clean "checksums.txt 缺少条目失败且不创建目标目录" "${BASE_URL}/missing-entry" "${TEST_TMP}/missing-entry-dir"
	run_case_signal_term_exits

	printf '\n汇总：通过 %d，失败 %d，跳过 %d\n' "$PASS_COUNT" "$FAIL_COUNT" "$SKIP_COUNT"
	if [ "$FAIL_COUNT" -ne 0 ]; then
		exit 1
	fi
}

main "$@"
