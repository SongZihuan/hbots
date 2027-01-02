package script_test

import (
	"encoding/json"
	"math"
	"math/big"
	"testing"

	commonpipeline "github.com/SongZihuan/hbots/botgate/common/pipeline"
	"github.com/SongZihuan/hbots/botgate/script"
)

func TestStarlarkNumericConversionsAndRoundTrip(t *testing.T) {
	inspectPipe, err := script.ParseStarlark("num-inspect.star", `pipeline(name = "num-inspect", kind = "query", mode = "sync")
def guard(ctx, inputs):
    return True
def run(ctx, inputs):
    v = inputs["v"]
    return {"type": type(v), "str": str(v), "value": v}
`)
	if err != nil {
		t.Fatalf("parse inspect: %v", err)
	}

	bigOverMaxUint64, ok := new(big.Int).SetString("18446744073709551616", 10)
	if !ok {
		t.Fatal("failed to construct big.Int")
	}
	var nilBigInt *big.Int
	type u64Payload struct {
		ID uint64 `json:"id"`
	}

	cases := []struct {
		name      string
		in        any
		wantType  string
		wantStr   string
		wantValue any
	}{
		{
			name:      "uint64_max_int64_plus_one",
			in:        uint64(math.MaxInt64) + 1,
			wantType:  "int",
			wantStr:   "9223372036854775808",
			wantValue: uint64(math.MaxInt64) + 1,
		},
		{
			name:      "uint64_max",
			in:        uint64(math.MaxUint64),
			wantType:  "int",
			wantStr:   "18446744073709551615",
			wantValue: uint64(math.MaxUint64),
		},
		{
			name:      "uint_value",
			in:        uint(42),
			wantType:  "int",
			wantStr:   "42",
			wantValue: int64(42),
		},
		{
			name:      "uint32_value",
			in:        uint32(math.MaxUint32),
			wantType:  "int",
			wantStr:   "4294967295",
			wantValue: int64(math.MaxUint32),
		},
		{
			name:      "big_int_ptr",
			in:        new(big.Int).Set(bigOverMaxUint64),
			wantType:  "int",
			wantStr:   "18446744073709551616",
			wantValue: json.Number("18446744073709551616"),
		},
		{
			name:      "big_int_nil_ptr",
			in:        nilBigInt,
			wantType:  "NoneType",
			wantStr:   "None",
			wantValue: nil,
		},
		{
			name:      "big_int_value",
			in:        *bigOverMaxUint64,
			wantType:  "int",
			wantStr:   "18446744073709551616",
			wantValue: json.Number("18446744073709551616"),
		},
		{
			name:      "json_number_over_max_uint64",
			in:        json.Number("18446744073709551616"),
			wantType:  "int",
			wantStr:   "18446744073709551616",
			wantValue: json.Number("18446744073709551616"),
		},
		{
			name:      "json_number_below_min_int64",
			in:        json.Number("-9223372036854775809"),
			wantType:  "int",
			wantStr:   "-9223372036854775809",
			wantValue: json.Number("-9223372036854775809"),
		},
		{
			name:      "json_number_exact_decimal_int",
			in:        json.Number("9007199254740993.0"),
			wantType:  "int",
			wantStr:   "9007199254740993",
			wantValue: int64(9007199254740993),
		},
		{
			name:      "json_number_exact_sci_int_fits_int64",
			in:        json.Number("9.007199254740993e15"),
			wantType:  "int",
			wantStr:   "9007199254740993",
			wantValue: int64(9007199254740993),
		},
		{
			name:      "json_number_exact_sci_int_1e20",
			in:        json.Number("1e20"),
			wantType:  "int",
			wantStr:   "100000000000000000000",
			wantValue: json.Number("100000000000000000000"),
		},
		{
			name:      "json_number_exact_neg_exp_int",
			in:        json.Number("100e-2"),
			wantType:  "int",
			wantStr:   "1",
			wantValue: int64(1),
		},
		{
			name:      "json_number_zero_huge_exp",
			in:        json.Number("0e999999999999999999999"),
			wantType:  "int",
			wantStr:   "0",
			wantValue: int64(0),
		},
		{
			name:      "json_number_fractional_stays_float",
			in:        json.Number("1.5"),
			wantType:  "float",
			wantStr:   "1.5",
			wantValue: float64(1.5),
		},
		{
			name:      "json_number_small_sci_stays_float",
			in:        json.Number("1e-5"),
			wantType:  "float",
			wantStr:   "1e-05",
			wantValue: float64(1e-5),
		},
		{
			name:      "json_number_huge_exp_safe_fallback",
			in:        json.Number("1e999999999"),
			wantType:  "string",
			wantStr:   "1e999999999",
			wantValue: "1e999999999",
		},
		{
			name:      "json_number_fraction_syntax_rejected",
			in:        json.Number("4/2"),
			wantType:  "string",
			wantStr:   "4/2",
			wantValue: "4/2",
		},
	}

	rt := newStubRuntime(inspectPipe)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runSingle(inspectPipe, "run", commonpipeline.StageRun, map[string]any{"v": tc.in}, rt)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if out["type"] != tc.wantType {
				t.Fatalf("type = %#v, want %q", out["type"], tc.wantType)
			}
			if out["str"] != tc.wantStr {
				t.Fatalf("str = %#v, want %q", out["str"], tc.wantStr)
			}
			if out["value"] != tc.wantValue {
				t.Fatalf("value = %T(%#v), want %T(%#v)", out["value"], out["value"], tc.wantValue, tc.wantValue)
			}
		})
	}

	t.Run("struct_fallback_preserves_uint64", func(t *testing.T) {
		out, err := runSingle(inspectPipe, "run", commonpipeline.StageRun, map[string]any{"v": u64Payload{ID: uint64(math.MaxUint64)}}, rt)
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if out["type"] != "dict" {
			t.Fatalf("type = %#v, want dict", out["type"])
		}
		m, ok := out["value"].(map[string]any)
		if !ok {
			t.Fatalf("value = %T(%#v), want map[string]any", out["value"], out["value"])
		}
		if m["id"] != uint64(math.MaxUint64) {
			t.Fatalf("id = %T(%#v), want uint64(%d)", m["id"], m["id"], uint64(math.MaxUint64))
		}
	})
}
