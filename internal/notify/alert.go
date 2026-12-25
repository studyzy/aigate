//
//
// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded a copy of the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
// A copy of the Apache 2.0 License is included in this file.
//
//

package notify

import (
	"context"
	"fmt"

	"aigate/internal/event"
	"aigate/internal/model"
)

// NotifyAlert 把阈值告警事件转成站内通知并投递给管理员；未知事件类型直接忽略并返回 nil。
func (s *Service) NotifyAlert(ctx context.Context, eventType string, data map[string]any) error {
	item, ok := alertItem(eventType, data)
	if !ok {
		return nil
	}
	return s.Send(ctx, item, Target{Roles: []string{model.RoleAdmin}})
}

// alertItem 按事件类型组装告警通知内容，只读 data；未知事件类型返回 ok=false。
func alertItem(eventType string, data map[string]any) (Item, bool) {
	switch eventType {
	case event.TypeAlertTriggered:
		rule := alertString(data, "rule")
		kind := alertString(data, "kind")
		window := alertString(data, "window")
		modelDisplay := alertString(data, "model")
		if modelDisplay == "" {
			modelDisplay = "全部模型"
		}
		value := alertFloat(data, "value")
		threshold := alertFloat(data, "threshold")
		return Item{
			Type:  eventType,
			Title: fmt.Sprintf("告警触发：%s", rule),
			Body: fmt.Sprintf("规则 %s（%s）命中：当前值 %s，阈值 %s，窗口 %s，模型：%s",
				rule, kind, formatAlertValue(kind, value), formatAlertValue(kind, threshold), window, modelDisplay),
		}, true
	case event.TypeAlertResolved:
		rule := alertString(data, "rule")
		kind := alertString(data, "kind")
		window := alertString(data, "window")
		triggeredAt := alertString(data, "triggered_at")
		return Item{
			Type:  eventType,
			Title: fmt.Sprintf("告警恢复：%s", rule),
			Body:  fmt.Sprintf("规则 %s（%s）已恢复；触发时间：%s，窗口：%s", rule, kind, triggeredAt, window),
		}, true
	default:
		return Item{}, false
	}
}

// alertString 读取字符串字段；缺字段或类型不符返回空串。
func alertString(data map[string]any, key string) string {
	v, _ := data[key].(string)
	return v
}

// alertFloat 读取浮点字段；缺字段或类型不符返回 0。
func alertFloat(data map[string]any, key string) float64 {
	v, _ := data[key].(float64)
	return v
}

// formatAlertValue 按规则类型格式化实测值/阈值：比例类转百分比，延迟类带秒，其余用 %g。
func formatAlertValue(kind string, v float64) string {
	switch kind {
	case "error_rate", "upstream_failure_rate":
		return fmt.Sprintf("%.2f%%", v*100)
	case "latency", "slow_request":
		return fmt.Sprintf("%.2f 秒", v)
	default:
		return fmt.Sprintf("%g", v)
	}
}
