package script

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"

	"go.starlark.net/starlark"
)

// --- Starlark 与 Go 值相互转换 ---

// kwargsToMap 将 Starlark 关键字参数列表转换为 Go 字符串键映射。
func kwargsToMap(kwargs []starlark.Tuple, allowSecretMarkers bool) map[string]any {
	out := make(map[string]any, len(kwargs))
	for _, kv := range kwargs {
		k, _ := starlark.AsString(kv[0])
		out[k] = starlarkToGo(kv[1], allowSecretMarkers)
	}
	return out
}

// starlarkToGo 将 Starlark 值转换为 Go 值；allowSecretMarkers 为 false 时密钥引用会被脱敏。
func starlarkToGo(v starlark.Value, allowSecretMarkers bool) any {
	switch val := v.(type) {
	case nil, starlark.NoneType:
		return nil
	case starlark.Bool:
		return bool(val)
	case starlark.Int:
		if i, ok := val.Int64(); ok {
			return i
		}
		if u, ok := val.Uint64(); ok {
			return u
		}
		return json.Number(val.String())
	case starlark.Float:
		return float64(val)
	case starlark.String:
		return string(val)
	case *starSecretRef:
		if allowSecretMarkers {
			return val.ref.ToMarker()
		}
		return val.ref.Redacted()
	case *starSecretTemplate:
		if allowSecretMarkers {
			return val.tpl.ToMarker()
		}
		return val.tpl.Redacted()
	case *starlark.List:
		out := make([]any, val.Len())
		for i := 0; i < val.Len(); i++ {
			out[i] = starlarkToGo(val.Index(i), allowSecretMarkers)
		}
		return out
	case starlark.Tuple:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = starlarkToGo(item, allowSecretMarkers)
		}
		return out
	case *starlark.Dict:
		out := make(map[string]any, val.Len())
		for _, item := range val.Items() {
			k, ok := starlark.AsString(item[0])
			if !ok {
				k = item[0].String()
			}
			out[k] = starlarkToGo(item[1], allowSecretMarkers)
		}
		return out
	default:
		return val.String()
	}
}

// goToStarlark 将 Go 值转换为 Starlark 值，保留大整数与 JSON 数字精度。
func goToStarlark(v any) (starlark.Value, error) {
	switch val := v.(type) {
	case nil:
		return starlark.None, nil
	case bool:
		return starlark.Bool(val), nil
	case int:
		return starlark.MakeInt(val), nil
	case int8:
		return starlark.MakeInt(int(val)), nil
	case int16:
		return starlark.MakeInt(int(val)), nil
	case int32:
		return starlark.MakeInt(int(val)), nil
	case int64:
		return starlark.MakeInt64(val), nil
	case uint:
		return starlark.MakeUint(val), nil
	case uint8:
		return starlark.MakeUint(uint(val)), nil
	case uint16:
		return starlark.MakeUint(uint(val)), nil
	case uint32:
		return starlark.MakeUint(uint(val)), nil
	case uint64:
		return starlark.MakeUint64(val), nil
	case uintptr:
		return starlark.MakeUint64(uint64(val)), nil
	case *big.Int:
		if val == nil {
			return starlark.None, nil
		}
		return starlark.MakeBigInt(val), nil
	case big.Int:
		return starlark.MakeBigInt(&val), nil
	case json.Number:
		return jsonNumberToStarlark(val), nil
	case float32:
		return starlark.Float(float64(val)), nil
	case float64:
		return starlark.Float(val), nil
	case string:
		return starlark.String(val), nil
	case map[string]any:
		d := starlark.NewDict(len(val))
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sv, err := goToStarlark(val[k])
			if err != nil {
				return nil, err
			}
			if err := d.SetKey(starlark.String(k), sv); err != nil {
				return nil, err
			}
		}
		return d, nil
	case map[string]string:
		d := starlark.NewDict(len(val))
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if err := d.SetKey(starlark.String(k), starlark.String(val[k])); err != nil {
				return nil, err
			}
		}
		return d, nil
	case []any:
		items := make([]starlark.Value, len(val))
		for i, item := range val {
			sv, err := goToStarlark(item)
			if err != nil {
				return nil, err
			}
			items[i] = sv
		}
		return starlark.NewList(items), nil
	case []string:
		items := make([]starlark.Value, len(val))
		for i, s := range val {
			items[i] = starlark.String(s)
		}
		return starlark.NewList(items), nil
	default:
		if raw, err := json.Marshal(val); err == nil {
			var normalized any
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&normalized); err == nil {
				switch normalized.(type) {
				case map[string]any, []any, bool, json.Number, float64, string, nil:
					return goToStarlark(normalized)
				}
			}
		}
		return starlark.String(fmt.Sprint(val)), nil
	}
}

const (
	// maxJSONNumberLen 限制精确大整数解析时允许的 JSON 数字字符串最大长度。
	maxJSONNumberLen = 1024
	// maxExactIntExp 限制精确大整数解析时允许的科学计数法指数绝对值上限。
	maxExactIntExp = 1000
)

// jsonNumberToStarlark 将 json.Number 尽量无损地转换为 Starlark 整数、浮点数或字符串。
func jsonNumberToStarlark(n json.Number) starlark.Value {
	if i, err := n.Int64(); err == nil {
		return starlark.MakeInt64(i)
	}
	s := n.String()
	if u, err := strconv.ParseUint(s, 10, 64); err == nil {
		return starlark.MakeUint64(u)
	}
	if bi, ok := parseExactJSONBigInt(s); ok {
		return starlark.MakeBigInt(bi)
	}
	if f, err := n.Float64(); err == nil {
		return starlark.Float(f)
	}
	return starlark.String(s)
}

// parseExactJSONBigInt 在数字长度与指数安全范围内将精确表示整数的 JSON 数字解析为 *big.Int。
func parseExactJSONBigInt(s string) (*big.Int, bool) {
	if len(s) == 0 || len(s) > maxJSONNumberLen {
		return nil, false
	}
	body := s
	if body[0] == '-' {
		body = body[1:]
	}
	mantissa, expStr, hasExp := body, "", false
	if idx := strings.IndexAny(body, "eE"); idx >= 0 {
		mantissa = body[:idx]
		expStr = body[idx+1:]
		hasExp = true
	}
	intPart, fracPart, hasDot := strings.Cut(mantissa, ".")
	if intPart == "" || !allASCIIDigits(intPart) || (hasDot && (fracPart == "" || !allASCIIDigits(fracPart))) {
		return nil, false
	}
	if hasExp {
		expDigits := expStr
		if expDigits != "" && (expDigits[0] == '+' || expDigits[0] == '-') {
			expDigits = expDigits[1:]
		}
		if expDigits == "" || !allASCIIDigits(expDigits) {
			return nil, false
		}
	}
	if !hasDot && !hasExp {
		bi, ok := new(big.Int).SetString(s, 10)
		return bi, ok
	}
	if strings.TrimLeft(intPart+fracPart, "0") == "" {
		return new(big.Int), true
	}
	if hasExp {
		exp, err := strconv.ParseInt(expStr, 10, 64)
		if err != nil || exp > maxExactIntExp || exp < -maxExactIntExp {
			return nil, false
		}
	}
	rat, ok := new(big.Rat).SetString(s)
	if !ok || !rat.IsInt() {
		return nil, false
	}
	return new(big.Int).Set(rat.Num()), true
}

// allASCIIDigits 报告 s 中的每个字节是否都是 ASCII 数字字符。
func allASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
