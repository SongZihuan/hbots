package service

import (
	"encoding/json"
	"fmt"
	"strings"
)

// maxActions 限制单条通知消息携带的动作按钮数量上限。
const maxActions = 16

// Action 表示随通知消息携带的通用可执行按钮；notify 仅负责存储与转发，不解释流水线或参数语义。
type Action struct {
	Label    string         `json:"label"`
	Pipeline string         `json:"pipeline"`
	Params   map[string]any `json:"params,omitempty"`
}

// normalizeActions 校验并深拷贝原始动作按钮列表。
func normalizeActions(raw any) ([]Action, error) {
	if raw == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("actions must be a JSON list: %w", err)
	}
	if string(encoded) == "null" {
		return nil, nil
	}
	var items []map[string]any
	if err := json.Unmarshal(encoded, &items); err != nil {
		return nil, fmt.Errorf("actions must be a list of objects")
	}
	if len(items) == 0 {
		return nil, nil
	}
	if len(items) > maxActions {
		return nil, fmt.Errorf("actions exceeds %d items", maxActions)
	}
	out := make([]Action, 0, len(items))
	for i, item := range items {
		action, err := parseAction(i, item)
		if err != nil {
			return nil, err
		}
		out = append(out, action)
	}
	cloned, err := cloneActions(out)
	if err != nil {
		return nil, err
	}
	return cloned, nil
}

// parseAction 解析并校验单个动作按钮对象。
func parseAction(i int, item map[string]any) (Action, error) {
	if item == nil {
		return Action{}, fmt.Errorf("actions[%d] must be an object", i)
	}
	for key := range item {
		if key != "label" && key != "pipeline" && key != "params" {
			return Action{}, fmt.Errorf("actions[%d] has unknown field %q", i, key)
		}
	}
	label, err := requiredActionString(item, "label")
	if err != nil {
		return Action{}, fmt.Errorf("actions[%d].%w", i, err)
	}
	pipeline, err := requiredActionString(item, "pipeline")
	if err != nil {
		return Action{}, fmt.Errorf("actions[%d].%w", i, err)
	}
	params, err := optionalActionParams(item["params"])
	if err != nil {
		return Action{}, fmt.Errorf("actions[%d].params %w", i, err)
	}
	return Action{Label: label, Pipeline: pipeline, Params: params}, nil
}

// requiredActionString 读取并校验动作按钮中的必需非空字符串字段。
func requiredActionString(item map[string]any, key string) (string, error) {
	raw, ok := item[key]
	if !ok || raw == nil {
		return "", fmt.Errorf("%s is required", key)
	}
	value, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", key)
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("%s is required", key)
	}
	return value, nil
}

// optionalActionParams 解析可选的动作按钮参数对象。
func optionalActionParams(raw any) (map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	params, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("must be an object")
	}
	return params, nil
}

// cloneActions 通过 JSON 往返深拷贝动作按钮切片。
func cloneActions(actions []Action) ([]Action, error) {
	if len(actions) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(actions)
	if err != nil {
		return nil, err
	}
	var cloned []Action
	if err := json.Unmarshal(raw, &cloned); err != nil {
		return nil, err
	}
	return cloned, nil
}

// encodeActions 将动作按钮切片序列化为 JSON 字符串。
func encodeActions(actions []Action) (string, error) {
	if len(actions) == 0 {
		return "[]", nil
	}
	raw, err := json.Marshal(actions)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// decodeActions 将数据库中的 JSON 字符串反序列化并校验为动作按钮切片。
func decodeActions(raw string) ([]Action, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == "[]" {
		return nil, nil
	}
	var decoded any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return nil, err
	}
	return normalizeActions(decoded)
}
