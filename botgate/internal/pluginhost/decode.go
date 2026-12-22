package pluginhost

import (
	"github.com/go-viper/mapstructure/v2"
)

// DecodeInto decodes an opaque plugin config payload into a typed struct
// that has already been populated with defaults.
func DecodeInto(raw any, target any) error {
	if raw == nil {
		return nil
	}
	dec, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		TagName:          "koanf",
		WeaklyTypedInput: true,
		DecodeHook: mapstructure.ComposeDecodeHookFunc(
			mapstructure.StringToTimeDurationHookFunc(),
			mapstructure.StringToSliceHookFunc(","),
		),
		Result: target,
	})
	if err != nil {
		return err
	}
	return dec.Decode(raw)
}
