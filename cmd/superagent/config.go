package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shubolab/superagent/internal/anthropic"
	"go.yaml.in/yaml/v3"
)

// 只允许持久化偏好。凭据、工作区、会话 ID 和免审批授权不进配置文件。
var configKeys = []string{
	"model", "base_url", "effort", "language", "theme", "permission_mode",
	"context_tokens", "max_output_tokens", "compact_percent", "discard_thinking",
	"timeout", "command_timeout", "model_retries", "parallel",
	"model_requests", "tool_requests", "history_bytes", "input_bytes", "output_bytes", "scan_bytes",
}

// 命令行、配置文件和配置预览共用同一套参数及类型。
func applyConfig(flags *flag.FlagSet, path string, explicit map[string]bool, coding bool) error {
	if path == "" && !explicit["config"] {
		return nil
	}
	f, err := os.Open(path)
	if !explicit["config"] && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()

	dec := yaml.NewDecoder(f)
	var doc yaml.Node
	if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
		return nil
	} else if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s 只允许一份 YAML 文档", path)
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("%s 需要单层 YAML 键值对", path)
	}
	seen := make(map[string]bool)
	fields := doc.Content[0].Content
	for i := 0; i < len(fields); i += 2 {
		k, v := fields[i], fields[i+1]
		key := k.Value
		if k.Kind != yaml.ScalarNode || !slices.Contains(configKeys, key) {
			return fmt.Errorf("%s:%d 未知配置项 %q", path, k.Line, key)
		}
		if seen[key] {
			return fmt.Errorf("%s:%d 重复配置 %s", path, k.Line, key)
		}
		seen[key] = true
		name := strings.ReplaceAll(key, "_", "-")
		value := flags.Lookup(name).Value.(flag.Getter).Get()
		if !validScalar(v, value) {
			return fmt.Errorf("%s:%d 的 %s 类型或格式无效，请检查 -%s 的用法", path, k.Line, key, name)
		}
		if explicit[name] || !coding && (key == "context_tokens" || key == "permission_mode" || key == "command_timeout") {
			continue
		}
		if err := flags.Set(name, v.Value); err != nil {
			return fmt.Errorf("%s:%d 的 %s 值无效", path, k.Line, key)
		}
		explicit[name] = true
	}
	return nil
}

func validScalar(n *yaml.Node, value any) bool {
	if n.Kind != yaml.ScalarNode {
		return false
	}
	switch value.(type) {
	case string:
		return n.Tag == "!!str" && strings.TrimSpace(n.Value) != "" && !strings.ContainsAny(n.Value, "\r\n\x00")
	case bool:
		return n.Tag == "!!bool" && (n.Value == "true" || n.Value == "false")
	case time.Duration:
		d, err := time.ParseDuration(n.Value)
		return n.Tag == "!!str" && err == nil && d > 0
	case int, uint64:
		// flag 按前缀识别进制，只接受无歧义的十进制整数。
		u, err := strconv.ParseUint(n.Value, 10, 64)
		return n.Tag == "!!int" && err == nil && strconv.FormatUint(u, 10) == n.Value
	}
	return false
}

// 只展示网关来源，路径可能含路由凭据。
func settingsYAML(flags *flag.FlagSet, coding, workspace bool) string {
	settings := yaml.Node{Kind: yaml.MappingNode}
	metered := flags.Lookup("context-tokens").Value.String() != "0"
	for _, key := range configKeys {
		switch key {
		case "permission_mode", "command_timeout":
			if !coding {
				continue
			}
		case "compact_percent":
			if !metered {
				continue
			}
		case "scan_bytes", "tool_requests":
			if !workspace && (key == "scan_bytes" || !metered) {
				continue
			}
		}
		value := flags.Lookup(strings.ReplaceAll(key, "_", "-")).Value.(flag.Getter).Get()
		if key == "base_url" {
			if value == "" {
				value = anthropic.DefaultEndpoint
			}
			u, err := url.Parse(value.(string))
			if err != nil || u.Hostname() == "" {
				continue
			}
			value = u.Scheme + "://" + u.Host
		}
		if value == "" {
			continue
		}
		if d, ok := value.(time.Duration); ok && d%time.Minute == 0 {
			value = fmt.Sprintf("%dm", d/time.Minute)
		}
		var v yaml.Node
		if err := v.Encode(value); err != nil {
			continue
		}
		settings.Content = append(settings.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, &v)
	}
	data, _ := yaml.Marshal(&settings)
	return strings.TrimSpace(string(data))
}
