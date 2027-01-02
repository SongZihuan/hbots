package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	commonopsapi "github.com/SongZihuan/hbots/hbots/internal/common/opsapi"
	opsclient "github.com/SongZihuan/hbots/hbots/internal/ops/client"
	opsconfig "github.com/SongZihuan/hbots/hbots/internal/ops/config"
	"github.com/SongZihuan/hbots/templates"
)

// Options 保存管理员命令行的连接覆写参数。
type Options struct {
	// ConfigPath 是 ops.yaml 路径覆写。
	ConfigPath string
	// OpsURL 是服务端 Ops 地址覆写。
	OpsURL string
	// OpsToken 是管理员 Bearer 令牌覆写。
	OpsToken string
	// Timeout 是 HTTP 请求超时；非正值时采用 [opsclient.DefaultTimeout]。
	Timeout time.Duration
}

// PairOutcome 保存成功完成配对后的结果与写入的配置文件路径。
type PairOutcome struct {
	ConfigPath string
	OpsURL     string
	Result     commonopsapi.PairRedeemResponse
}

// PushTarget 描述一条待推送的本地 Starlark 流水线及其目标名称。
type PushTarget struct {
	Name     string
	FilePath string
}

// Connect 按“参数 > 环境变量 > ops.yaml”解析连接信息并构造 [*opsclient.Client]。
// requireToken 为 true 时，若解析出的管理员令牌为空则直接返回错误。
func Connect(opts Options, requireToken bool) (*opsclient.Client, string, string, error) {
	cfgPath, opsURL, opsToken, err := opsconfig.Resolve(opts.ConfigPath, opts.OpsURL, opts.OpsToken)
	if err != nil {
		return nil, "", "", err
	}
	if requireToken && opsToken == "" {
		return nil, "", "", fmt.Errorf("缺少管理员 Token：请先运行 hbots ops pair，或通过 --ops-token / HBOTS_OPS_TOKEN 指定")
	}
	cl, err := opsclient.New(opsURL, opsToken, opts.Timeout)
	if err != nil {
		return nil, "", "", err
	}
	return cl, cfgPath, opsURL, nil
}

// Pair 先预检本地配置路径可写性（避免误消费一次性配对码），再向服务端兑换管理员令牌并原子落盘。
func Pair(ctx context.Context, opts Options, code, name string) (PairOutcome, error) {
	cl, cfgPath, opsURL, err := Connect(opts, false)
	if err != nil {
		return PairOutcome{}, err
	}
	if err := opsconfig.CheckWritable(cfgPath); err != nil {
		return PairOutcome{}, fmt.Errorf("配对前检查管理员配置路径失败（未消费配对码）：%w", err)
	}
	res, err := cl.Pair(ctx, code, name)
	if err != nil {
		return PairOutcome{}, err
	}
	if strings.TrimSpace(res.Token) == "" {
		return PairOutcome{}, fmt.Errorf("服务端未返回有效管理员 Token")
	}
	if err := opsconfig.SaveOps(cfgPath, opsURL, res.Token); err != nil {
		return PairOutcome{}, fmt.Errorf(
			"服务端配对已成功，但写入本地配置文件失败（%s）：%w\n"+
				"配对信息：user_id=%s name=%s token_id=%s\n"+
				"请立即妥善保存管理员 Token（不会再次显示）：\n%s\n"+
				"恢复指引：请手动将 ops_url（%s）与 ops_token 写入 %s（权限 0600），或通过环境变量 HBOTS_OPS_URL / HBOTS_OPS_TOKEN 使用。",
			cfgPath, err,
			res.User.ID, res.User.Name, res.TokenID,
			res.Token,
			opsURL, cfgPath,
		)
	}
	return PairOutcome{
		ConfigPath: cfgPath,
		OpsURL:     opsURL,
		Result:     res,
	}, nil
}

// ResolvePushTargets 解析 `hbots ops pipeline push` 的单条或批量推送目标。
func ResolvePushTargets(flagName, flagFile string, args []string) ([]PushTarget, error) {
	name, filePath := strings.TrimSpace(flagName), strings.TrimSpace(flagFile)
	switch len(args) {
	case 0:
		if name == "" {
			return nil, fmt.Errorf("缺少流水线名称：请传入位置参数、--name 或 .star 文件路径")
		}
		return []PushTarget{{Name: name, FilePath: filePath}}, nil
	case 1:
		a := strings.TrimSpace(args[0])
		if name == "" && filePath == "" && isStarFile(a) {
			return []PushTarget{{Name: strings.TrimSuffix(filepath.Base(a), filepath.Ext(a)), FilePath: a}}, nil
		}
		if name == "" {
			name = a
		} else if filePath == "" {
			filePath = a
		}
		return []PushTarget{{Name: name, FilePath: filePath}}, nil
	case 2:
		a0, a1 := strings.TrimSpace(args[0]), strings.TrimSpace(args[1])
		if !isStarFile(a0) {
			if name != "" || filePath != "" {
				return nil, fmt.Errorf("指定两个位置参数时不能同时指定 --name 或 --file")
			}
			return []PushTarget{{Name: a0, FilePath: a1}}, nil
		}
	}
	if name != "" || filePath != "" {
		return nil, fmt.Errorf("批量推送多个文件时不能同时指定 --name 或 --file")
	}
	targets := make([]PushTarget, 0, len(args))
	for _, raw := range args {
		a := strings.TrimSpace(raw)
		if !isStarFile(a) {
			return nil, fmt.Errorf("批量推送多个文件时所有参数必须为 .star 文件路径，且不能指定显式流水线名或 --name（无效参数：%s）", a)
		}
		targets = append(targets, PushTarget{Name: strings.TrimSuffix(filepath.Base(a), filepath.Ext(a)), FilePath: a})
	}
	return targets, nil
}

// ListTemplates 返回二进制内置的官方流水线模板列表。
func ListTemplates() []templates.Template { return templates.List() }

// ExportTemplate 将指定名称的内置模板导出到 destDir（为空时默认 ./<模板名>）。
func ExportTemplate(name, destDir string, force bool) (templates.Template, string, []string, error) {
	tpl, err := templates.Get(name)
	if err != nil {
		return templates.Template{}, "", nil, err
	}
	if destDir == "" {
		destDir = "." + string(filepath.Separator) + tpl.Name
	} else if destDir = strings.TrimSpace(destDir); destDir == "" {
		return templates.Template{}, "", nil, fmt.Errorf("目标目录不能为空")
	}
	written, err := tpl.Export(destDir, force)
	if err != nil {
		return templates.Template{}, "", nil, err
	}
	return tpl, destDir, written, nil
}

func isStarFile(s string) bool {
	ext := filepath.Ext(s)
	return strings.EqualFold(ext, ".star") && strings.TrimSuffix(filepath.Base(s), ext) != ""
}
