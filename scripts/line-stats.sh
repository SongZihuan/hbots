#!/usr/bin/env bash
set -euo pipefail

# 用法: scripts/line-stats.sh [base_ref] [head_ref]
# 说明:
#   - 对比基准 base_ref 默认取 HEAD~1，目标 head_ref 默认取 HEAD。
#   - 模块以 go.work 的 use 声明为准，自动从 base 与 head 两棵树读取；
#     若对应树不含 go.work，则回退到 go.mod 所在目录；嵌套模块按最近的模块目录归属。
#   - 若在 GitHub Actions 环境设置了 GITHUB_STEP_SUMMARY，则同时追加写入该文件与标准输出；
#     本地未设置时仅打印到标准输出。
#   - 仅做统计与展示，不设置失败阈值。

EMPTY_TREE="4b825dc642cb6eb9a060e54bf8d69288fbee4904"

repo_root="$(git rev-parse --show-toplevel)"
cd "${repo_root}"

base_input="${1:-HEAD~1}"
head_ref="${2:-HEAD}"

if [ "${base_input}" = "${EMPTY_TREE}" ]; then
  diff_base="${EMPTY_TREE}"
else
  if merge_base="$(git merge-base "${base_input}" "${head_ref}" 2>/dev/null)" && [ -n "${merge_base}" ]; then
    diff_base="${merge_base}"
  else
    diff_base="${base_input}"
  fi
fi

if [ "${diff_base}" = "${EMPTY_TREE}" ]; then
  base_label="空树"
else
  base_label="$(git rev-parse --short "${diff_base}" 2>/dev/null || printf '%s' "${diff_base}")"
fi
head_label="$(git rev-parse --short "${head_ref}" 2>/dev/null || printf '%s' "${head_ref}")"

tmp_dir="$(mktemp -d)"
cleanup() {
  rm -rf -- "${tmp_dir}"
}
trap cleanup EXIT

parse_go_work_modules() {
  local ref="$1"
  local mods_out="$2"

  git show "${ref}:go.work" | awk '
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
  ' > "${mods_out}"
}

collect_tree_info() {
  local ref="$1"
  local mods_out="$2"
  local pkgs_out="$3"
  local has_go_work=0

  : > "${mods_out}"
  : > "${pkgs_out}"

  if git cat-file -e "${ref}:go.work" 2>/dev/null; then
    has_go_work=1
    parse_go_work_modules "${ref}" "${mods_out}"
  fi

  git -c core.quotepath=false ls-tree -r --name-only "${ref}" | awk \
    -v has_go_work="${has_go_work}" \
    -v mods_out="${mods_out}" \
    -v pkgs_out="${pkgs_out}" '
    function basename_of(p,    i, ch) {
      for (i = length(p); i >= 1; i--) {
        ch = substr(p, i, 1)
        if (ch == "/") {
          return substr(p, i + 1)
        }
      }
      return p
    }
    function dirname_of(p,    i, ch) {
      for (i = length(p); i >= 1; i--) {
        ch = substr(p, i, 1)
        if (ch == "/") {
          return substr(p, 1, i - 1)
        }
      }
      return "."
    }
    {
      fname = basename_of($0)
      dir = dirname_of($0)
      if (!has_go_work && fname == "go.mod") {
        print dir >> mods_out
      }
      if (fname ~ /\.go$/) {
        print dir >> pkgs_out
      }
    }
  '

  LC_ALL=C sort -u -o "${mods_out}" "${mods_out}"
  LC_ALL=C sort -u -o "${pkgs_out}" "${pkgs_out}"
}

base_mods="${tmp_dir}/base_mods"
base_pkgs="${tmp_dir}/base_pkgs"
head_mods="${tmp_dir}/head_mods"
head_pkgs="${tmp_dir}/head_pkgs"
all_mods="${tmp_dir}/all_mods"
all_pkgs="${tmp_dir}/all_pkgs"
added_mods="${tmp_dir}/added_mods"
deleted_mods="${tmp_dir}/deleted_mods"
added_pkgs="${tmp_dir}/added_pkgs"
deleted_pkgs="${tmp_dir}/deleted_pkgs"

collect_tree_info "${diff_base}" "${base_mods}" "${base_pkgs}"
collect_tree_info "${head_ref}" "${head_mods}" "${head_pkgs}"

LC_ALL=C sort -u "${base_mods}" "${head_mods}" > "${all_mods}"
LC_ALL=C sort -u "${base_pkgs}" "${head_pkgs}" > "${all_pkgs}"
LC_ALL=C comm -13 "${base_mods}" "${head_mods}" > "${added_mods}"
LC_ALL=C comm -23 "${base_mods}" "${head_mods}" > "${deleted_mods}"
LC_ALL=C comm -13 "${base_pkgs}" "${head_pkgs}" > "${added_pkgs}"
LC_ALL=C comm -23 "${base_pkgs}" "${head_pkgs}" > "${deleted_pkgs}"

file_counts="$(
  git -c core.quotepath=false -c diff.renames=true diff --name-status -M "${diff_base}" "${head_ref}" | awk -F '\t' '
    $1 ~ /^A/ { a++ }
    $1 ~ /^D/ { d++ }
    $1 ~ /^R/ { r++ }
    END { printf "%d %d %d\n", a + 0, d + 0, r + 0 }
  '
)"
read -r added_files deleted_files renamed_files <<< "${file_counts}"

report="$(
  git -c core.quotepath=false -c diff.renames=true diff --numstat -M "${diff_base}" "${head_ref}" | awk -F '\t' \
    -v all_mods_file="${all_mods}" \
    -v all_pkgs_file="${all_pkgs}" \
    -v added_mods_file="${added_mods}" \
    -v deleted_mods_file="${deleted_mods}" \
    -v added_pkgs_file="${added_pkgs}" \
    -v deleted_pkgs_file="${deleted_pkgs}" \
    -v added_files="${added_files}" \
    -v deleted_files="${deleted_files}" \
    -v renamed_files="${renamed_files}" \
    -v base_label="${base_label}" \
    -v head_label="${head_label}" '
    function trim_leading_slash(s) {
      while (substr(s, 1, 1) == "/") {
        s = substr(s, 2)
      }
      return s
    }

    function normalize_path(p,    open_idx, close_idx, prefix, inner, suffix, arrow_idx, new_part, res) {
      open_idx = index(p, "{")
      close_idx = index(p, "}")
      if (open_idx > 0 && close_idx > open_idx) {
        prefix = substr(p, 1, open_idx - 1)
        inner = substr(p, open_idx + 1, close_idx - open_idx - 1)
        suffix = substr(p, close_idx + 1)
        arrow_idx = index(inner, " => ")
        if (arrow_idx > 0) {
          new_part = substr(inner, arrow_idx + 4)
          res = prefix new_part suffix
          gsub(/\/\/+/, "/", res)
          return trim_leading_slash(res)
        }
      }
      arrow_idx = index(p, " => ")
      if (arrow_idx > 0) {
        res = substr(p, arrow_idx + 4)
        gsub(/\/\/+/, "/", res)
        return trim_leading_slash(res)
      }
      return trim_leading_slash(p)
    }

    function basename_of(p,    i, ch) {
      for (i = length(p); i >= 1; i--) {
        ch = substr(p, i, 1)
        if (ch == "/") {
          return substr(p, i + 1)
        }
      }
      return p
    }

    function dirname_of(p,    i, ch) {
      for (i = length(p); i >= 1; i--) {
        ch = substr(p, i, 1)
        if (ch == "/") {
          return substr(p, 1, i - 1)
        }
      }
      return "."
    }

    function find_module(p,    cur) {
      cur = dirname_of(p)
      while (1) {
        if (is_mod[cur]) {
          return cur
        }
        if (cur == ".") {
          return root_label
        }
        cur = dirname_of(cur)
      }
    }

    function format_list_file(filepath,    line, out) {
      out = ""
      while ((getline line < filepath) > 0) {
        if (line == "") continue
        out = (out == "" ? "`" line "`" : out "、`" line "`")
      }
      close(filepath)
      if (out == "") return "无"
      return out
    }

    function fmt(a, d) {
      return sprintf("+%d / -%d", a + 0, d + 0)
    }

    function fmt_change(a, d,    v) {
      v = a + d
      if (v == 0) return ""
      return sprintf("%d", v)
    }

    function fmt_net(a, d,    v) {
      v = a - d
      if (v == 0) return ""
      if (v > 0) return sprintf("+%d", v)
      return sprintf("%d", v)
    }

    function mod_before(a, b,    ab, bb, at, bt, j, c) {
      ab = mod_add[a, "biz"] + mod_del[a, "biz"]
      bb = mod_add[b, "biz"] + mod_del[b, "biz"]
      if (ab != bb) return ab > bb
      at = 0
      bt = 0
      for (j = 1; j <= 4; j++) {
        c = cat_order[j]
        at += mod_add[a, c] + mod_del[a, c]
        bt += mod_add[b, c] + mod_del[b, c]
      }
      if (at != bt) return at > bt
      return (a "") < (b "")
    }

    function dir_before(a, b,    ab, bb, at, bt, j, c) {
      ab = dir_add[a, "biz"] + dir_del[a, "biz"]
      bb = dir_add[b, "biz"] + dir_del[b, "biz"]
      if (ab != bb) return ab > bb
      at = 0
      bt = 0
      for (j = 1; j <= 4; j++) {
        c = cat_order[j]
        at += dir_add[a, c] + dir_del[a, c]
        bt += dir_add[b, c] + dir_del[b, c]
      }
      if (at != bt) return at > bt
      return (a "") < (b "")
    }

    function build_row(label, vals, n,    line, i) {
      line = "| " label
      for (i = 1; i <= n; i++) {
        line = line " |"
        if (vals[i] != "") {
          line = line " " vals[i]
        }
      }
      return line " |"
    }

    function print_table_header(first_col, vis,    hdr, sep, j, c) {
      hdr = "| " first_col
      sep = "|---"
      for (j = 1; j <= 4; j++) {
        c = cat_order[j]
        if (!vis[c]) continue
        hdr = hdr " | " cat_title[c] "变更 | " cat_title[c] "净增"
        sep = sep "|---:|---:"
      }
      print hdr " |"
      print sep "|"
    }

    BEGIN {
      root_label = "根目录"
      cat_order[1] = "biz"
      cat_order[2] = "test"
      cat_order[3] = "doc"
      cat_order[4] = "other"
      cat_title["biz"] = "业务"
      cat_title["test"] = "测试"
      cat_title["doc"] = "文档"
      cat_title["other"] = "其它"
      changed_lines = 0
      mod_count = 0
      while ((getline line < all_mods_file) > 0) {
        if (line == "") continue
        mod_count++
        mod_list[mod_count] = line
        is_mod[line] = 1
      }
      close(all_mods_file)

      if (!is_mod["."]) {
        mod_count++
        mod_list[mod_count] = root_label
      }

      while ((getline line < all_pkgs_file) > 0) {
        if (line == "") continue
        is_pkg[line] = 1
      }
      close(all_pkgs_file)
    }

    NF >= 3 {
      # 跳过二进制文件变更
      if ($1 == "-" || $2 == "-") next

      add = $1 + 0
      del = $2 + 0
      if (add == 0 && del == 0) next
      changed_lines += add + del

      path = normalize_path($3)
      if (path == "") next

      fname = basename_of(path)
      dir = dirname_of(path)
      mod = find_module(path)

      # 分类规则优先级：测试 > 文档 > 业务 > 其它
      if (fname ~ /_test\.go$/ || path ~ /^tests\// || index(path, "/tests/") > 0) {
        cat = "test"
      } else if (fname ~ /\.md$/ || fname == "doc.go") {
        cat = "doc"
      } else if (fname ~ /\.go$/) {
        cat = "biz"
      } else {
        cat = "other"
      }

      mod_add[mod, cat] += add
      mod_del[mod, cat] += del
      tot_add[cat] += add
      tot_del[cat] += del

      if (is_pkg[dir]) {
        if (!dir_seen[dir]++) {
          dir_count++
          dir_list[dir_count] = dir
        }
        dir_add[dir, cat] += add
        dir_del[dir, cat] += del
      }
    }

    END {
      print "## 代码变更行数统计"
      print ""
      printf "对比基准：`%s..%s`\n", base_label, head_label
      print ""
      print "### 按模块统计"
      print ""

      if (changed_lines == 0) {
        print "| 模块 | 业务 | 测试 | 文档 | 其它 | 合计 |"
        print "| :--- | ---: | ---: | ---: | ---: | ---: |"

        for (i = 1; i <= mod_count; i++) {
          m = mod_list[i]
          row_add = mod_add[m, "biz"] + mod_add[m, "test"] + mod_add[m, "doc"] + mod_add[m, "other"]
          row_del = mod_del[m, "biz"] + mod_del[m, "test"] + mod_del[m, "doc"] + mod_del[m, "other"]
          printf "| %s | %s | %s | %s | %s | %s |\n",
            m,
            fmt(mod_add[m, "biz"], mod_del[m, "biz"]),
            fmt(mod_add[m, "test"], mod_del[m, "test"]),
            fmt(mod_add[m, "doc"], mod_del[m, "doc"]),
            fmt(mod_add[m, "other"], mod_del[m, "other"]),
            fmt(row_add, row_del)
        }

        grand_add = tot_add["biz"] + tot_add["test"] + tot_add["doc"] + tot_add["other"]
        grand_del = tot_del["biz"] + tot_del["test"] + tot_del["doc"] + tot_del["other"]
        printf "| **合计** | **%s** | **%s** | **%s** | **%s** | **%s** |\n",
          fmt(tot_add["biz"], tot_del["biz"]),
          fmt(tot_add["test"], tot_del["test"]),
          fmt(tot_add["doc"], tot_del["doc"]),
          fmt(tot_add["other"], tot_del["other"]),
          fmt(grand_add, grand_del)

        print ""
        print "### 按 Go 包目录统计"
        print ""
        if (dir_count == 0) {
          print "本次变更无 Go 包目录改动。"
        } else {
          for (i = 2; i <= dir_count; i++) {
            key = dir_list[i]
            j = i - 1
            while (j >= 1 && dir_list[j] > key) {
              dir_list[j + 1] = dir_list[j]
              j--
            }
            dir_list[j + 1] = key
          }

          print "| 包目录 | 业务 | 测试 | 文档 | 其它 | 合计 |"
          print "| :--- | ---: | ---: | ---: | ---: | ---: |"
          for (i = 1; i <= dir_count; i++) {
            d = dir_list[i]
            d_add = dir_add[d, "biz"] + dir_add[d, "test"] + dir_add[d, "doc"] + dir_add[d, "other"]
            d_del = dir_del[d, "biz"] + dir_del[d, "test"] + dir_del[d, "doc"] + dir_del[d, "other"]
            printf "| %s | %s | %s | %s | %s | %s |\n",
              d,
              fmt(dir_add[d, "biz"], dir_del[d, "biz"]),
              fmt(dir_add[d, "test"], dir_del[d, "test"]),
              fmt(dir_add[d, "doc"], dir_del[d, "doc"]),
              fmt(dir_add[d, "other"], dir_del[d, "other"]),
              fmt(d_add, d_del)
          }
        }
      } else {
        for (j = 1; j <= 4; j++) {
          c = cat_order[j]
          if (tot_add[c] + tot_del[c] > 0) mod_vis[c] = 1
        }

        active_mod_count = 0
        for (i = 1; i <= mod_count; i++) {
          m = mod_list[i]
          row_change = 0
          for (j = 1; j <= 4; j++) {
            c = cat_order[j]
            row_change += mod_add[m, c] + mod_del[m, c]
          }
          if (row_change > 0) {
            active_mod_count++
            active_mods[active_mod_count] = m
          }
        }

        for (i = 2; i <= active_mod_count; i++) {
          key = active_mods[i]
          j = i - 1
          while (j >= 1 && mod_before(key, active_mods[j])) {
            active_mods[j + 1] = active_mods[j]
            j--
          }
          active_mods[j + 1] = key
        }

        print_table_header("模块", mod_vis)
        for (i = 1; i <= active_mod_count; i++) {
          m = active_mods[i]
          k = 0
          for (j = 1; j <= 4; j++) {
            c = cat_order[j]
            if (!mod_vis[c]) continue
            k++
            cells[k] = fmt_change(mod_add[m, c], mod_del[m, c])
            k++
            cells[k] = fmt_net(mod_add[m, c], mod_del[m, c])
          }
          print build_row(m, cells, k)
        }

        k = 0
        for (j = 1; j <= 4; j++) {
          c = cat_order[j]
          if (!mod_vis[c]) continue
          k++
          cells[k] = fmt_change(tot_add[c], tot_del[c])
          k++
          cells[k] = fmt_net(tot_add[c], tot_del[c])
        }
        print build_row("合计", cells, k)

        print ""
        print "### 按 Go 包目录统计"
        print ""
        if (dir_count == 0) {
          print "本次变更无 Go 包目录改动。"
        } else {
          for (j = 1; j <= 4; j++) {
            c = cat_order[j]
            pkg_tot_add[c] = 0
            pkg_tot_del[c] = 0
          }
          for (i = 1; i <= dir_count; i++) {
            d = dir_list[i]
            for (j = 1; j <= 4; j++) {
              c = cat_order[j]
              pkg_tot_add[c] += dir_add[d, c]
              pkg_tot_del[c] += dir_del[d, c]
            }
          }
          for (j = 1; j <= 4; j++) {
            c = cat_order[j]
            if (pkg_tot_add[c] + pkg_tot_del[c] > 0) dir_vis[c] = 1
          }

          for (i = 2; i <= dir_count; i++) {
            key = dir_list[i]
            j = i - 1
            while (j >= 1 && dir_before(key, dir_list[j])) {
              dir_list[j + 1] = dir_list[j]
              j--
            }
            dir_list[j + 1] = key
          }

          print_table_header("包目录", dir_vis)
          for (i = 1; i <= dir_count; i++) {
            d = dir_list[i]
            k = 0
            for (j = 1; j <= 4; j++) {
              c = cat_order[j]
              if (!dir_vis[c]) continue
              k++
              cells[k] = fmt_change(dir_add[d, c], dir_del[d, c])
              k++
              cells[k] = fmt_net(dir_add[d, c], dir_del[d, c])
            }
            print build_row(d, cells, k)
          }

          k = 0
          for (j = 1; j <= 4; j++) {
            c = cat_order[j]
            if (!dir_vis[c]) continue
            k++
            cells[k] = fmt_change(pkg_tot_add[c], pkg_tot_del[c])
            k++
            cells[k] = fmt_net(pkg_tot_add[c], pkg_tot_del[c])
          }
          print build_row("合计", cells, k)
        }
      }

      print ""
      print "### 文件与结构变化"
      print ""
      printf "- 文件变化：新建 %d、删除 %d、重命名 %d\n", added_files + 0, deleted_files + 0, renamed_files + 0
      printf "- 新建模块：%s\n", format_list_file(added_mods_file)
      printf "- 删除模块：%s\n", format_list_file(deleted_mods_file)
      printf "- 新建 Go 包目录：%s\n", format_list_file(added_pkgs_file)
      printf "- 删除 Go 包目录：%s\n", format_list_file(deleted_pkgs_file)
    }
  '
)"

printf '%s\n' "${report}"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  printf '%s\n' "${report}" >> "${GITHUB_STEP_SUMMARY}"
fi
