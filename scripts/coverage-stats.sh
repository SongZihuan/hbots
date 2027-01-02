#!/usr/bin/env bash
set -euo pipefail

# 用法: scripts/coverage-stats.sh [profile_dir] [output_file]
# 说明:
#   - 统计口径与 scripts/line-stats.sh 保持一致：优先从 go.work 的 use 声明读取模块目录；
#     若仓库不含 go.work，则回退到 go.mod 所在目录。
#   - 未传入 profile_dir 时，会在临时目录内对各模块执行 go test -coverprofile 收集覆盖率；
#     传入 profile_dir 时，直接读取其中的 cover-<模块>.out（模块根目录为 cover-root.out，
#     多级路径的 "/" 替换为 "-"）。
#   - 传入 output_file 时，会将 Markdown 结果写入该文件并同时输出到标准输出；
#     未传入时仅打印到标准输出。
#   - 仅做统计与展示，不设置覆盖率失败阈值。

orig_pwd="$(pwd)"
profile_dir="${1:-}"
output_file="${2:-}"

resolve_path() {
  local p="$1"
  if [ -z "${p}" ]; then
    return 0
  fi
  case "${p}" in
    /*) printf '%s' "${p}" ;;
    *) printf '%s/%s' "${orig_pwd}" "${p}" ;;
  esac
}

if [ -n "${profile_dir}" ]; then
  if [ -d "${profile_dir}" ]; then
    profile_dir="$(cd "${profile_dir}" && pwd)"
  else
    profile_dir="$(resolve_path "${profile_dir}")"
  fi
fi

if [ -n "${output_file}" ]; then
  output_file="$(resolve_path "${output_file}")"
fi

repo_root="$(git rev-parse --show-toplevel)"
cd "${repo_root}"

tmp_dir="$(mktemp -d)"
cleanup() {
  rm -rf -- "${tmp_dir}"
}
trap cleanup EXIT

# 解析 go.work 中的 use 声明，与 scripts/line-stats.sh 保持一致
parse_go_work_modules() {
  awk '
    {
      line = $0
      sub(/\/\/.*$/, "", line)
      gsub(/^[[:space:]]+|[[:space:]]+$/, "", line)
      if (line == "") next

      if (in_use) {
        if (line == ")") {
          in_use = 0
          next
        }
        dir = line
        if (sub(/[[:space:]]*\)$/, "", dir)) {
          in_use = 0
        }
      } else if (line ~ /^use[[:space:]]*\(/) {
        sub(/^use[[:space:]]*\([[:space:]]*/, "", line)
        if (line == ")") {
          next
        }
        if (line ~ /\)$/) {
          sub(/[[:space:]]*\)$/, "", line)
          dir = line
        } else {
          in_use = 1
          if (line == "") next
          dir = line
        }
      } else if (line ~ /^use[[:space:]]+/) {
        sub(/^use[[:space:]]+/, "", line)
        dir = line
      } else {
        next
      }

      gsub(/^[[:space:]]+|[[:space:]]+$/, "", dir)
      gsub(/^"|"$/, "", dir)
      gsub(/^`|`$/, "", dir)
      if (dir == "") next
      while (substr(dir, 1, 2) == "./") {
        dir = substr(dir, 3)
      }
      while (length(dir) > 1 && substr(dir, length(dir), 1) == "/") {
        dir = substr(dir, 1, length(dir) - 1)
      }
      if (dir == "") dir = "."
      print dir
    }
  ' go.work
}

discover_modules() {
  if [ -f go.work ]; then
    parse_go_work_modules
  else
    git -c core.quotepath=false ls-tree -r --name-only HEAD | awk '
      $0 == "go.mod" { print "."; next }
      /\/go\.mod$/ {
        sub(/\/go\.mod$/, "")
        print
      }
    '
  fi | LC_ALL=C sort -u
}

modules=()
while IFS= read -r mod_dir; do
  [ -n "${mod_dir}" ] || continue
  modules+=("${mod_dir}")
done < <(discover_modules)

profile_key_for() {
  local module="$1"
  if [ "${module}" = "." ]; then
    printf 'root'
  else
    printf '%s' "${module//\//-}"
  fi
}

# 本地直接运行时自动为各模块生成 coverprofile
if [ -z "${profile_dir}" ]; then
  profile_dir="${tmp_dir}/profiles"
  mkdir -p "${profile_dir}"
  if [ "${#modules[@]}" -gt 0 ]; then
    for module in "${modules[@]}"; do
      profile_key="$(profile_key_for "${module}")"
      (cd "${module}" && go test -coverprofile="${profile_dir}/cover-${profile_key}.out" ./... >&2)
    done
  fi
fi

mod_rows=""
pkg_rows=""
pkg_profile="${tmp_dir}/pkg-scratch.coverprofile"

if [ "${#modules[@]}" -gt 0 ]; then
  for module in "${modules[@]}"; do
    profile_key="$(profile_key_for "${module}")"
    profile="${profile_dir}/cover-${profile_key}.out"
    if [ ! -f "${profile}" ]; then
      mod_rows="${mod_rows}| ${module} | 未收集 |"$'\n'
      continue
    fi
    if [ "$(wc -l < "${profile}")" -le 1 ]; then
      mod_rows="${mod_rows}| ${module} | 无可执行语句 |"$'\n'
      continue
    fi

    total_pct="$(cd "${module}" && go tool cover -func="${profile}" | awk '/^total:/ {print $NF}')"
    mod_path="$(cd "${module}" && GOWORK=off go list -m)"
    mod_rows="${mod_rows}| ${module} | ${total_pct} |"$'\n'

    header="$(head -n 1 "${profile}")"
    while IFS= read -r pkg; do
      [ -n "${pkg}" ] || continue
      {
        printf '%s\n' "${header}"
        awk -v p="${pkg}" 'NR > 1 { f = $1; sub(/\/[^\/]+:.*$/, "", f); if (f == p) print }' "${profile}"
      } > "${pkg_profile}"
      pkg_pct="$(cd "${module}" && go tool cover -func="${pkg_profile}" | awk '/^total:/ {print $NF}')"
      if [ "${pkg}" = "${mod_path}" ]; then
        short_pkg="${module}"
      elif [ "${module}" = "." ]; then
        short_pkg="${pkg#"${mod_path}/"}"
      else
        short_pkg="${module}${pkg#"${mod_path}"}"
      fi
      pkg_rows="${pkg_rows}| ${short_pkg} | ${pkg_pct} |"$'\n'
    done < <(awk 'NR > 1 { f = $1; sub(/\/[^\/]+:.*$/, "", f); print f }' "${profile}" | LC_ALL=C sort -u)
  done
fi

report_file="${tmp_dir}/coverage.md"
{
  echo "## 测试覆盖率统计"
  echo ""
  echo "### 按模块统计"
  echo ""
  echo "| 模块 | 覆盖率 |"
  echo "| :--- | ---: |"
  printf '%s' "${mod_rows}"
  echo ""
  echo "### 按 Go 包统计"
  echo ""
  if [ -n "${pkg_rows}" ]; then
    echo "| 包 | 覆盖率 |"
    echo "| :--- | ---: |"
    printf '%s' "${pkg_rows}"
  else
    echo "无含可执行语句的 Go 包。"
  fi
  echo ""
  echo "注：仅列出含可执行语句的 Go 包；不含可执行语句的模块标注为「无可执行语句」。"
} > "${report_file}"

if [ -n "${output_file}" ]; then
  mkdir -p "$(dirname "${output_file}")"
  cp "${report_file}" "${output_file}"
  cat "${output_file}"
else
  cat "${report_file}"
fi
