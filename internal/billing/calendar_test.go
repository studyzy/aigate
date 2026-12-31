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

package billing_test

import (
	"testing"
	"time"

	"github.com/tencentcloud/aigate/internal/billing"
	"github.com/tencentcloud/aigate/internal/model"
)

// 覆盖表键由业务时区日期标签生成，IsPeak 传入的却是峰谷调度时区的时间；日历必须
// 自行归一到业务时区，否则跨时区时覆盖表命中与星期兜底都会错一天。
func TestNewCalendar_NormalizesToBusinessTimezone(t *testing.T) {
	business, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("load business location: %v", err)
	}
	prev := model.BusinessLocation()
	model.SetLocation(business)
	t.Cleanup(func() { model.SetLocation(prev) })

	cal := billing.NewCalendar(map[string]bool{"2026-10-02": false})
	// 20:00 UTC = 次日 04:00 业务时区；按 UTC 会查 2026-10-01（周四，工作日）。
	inScheduleZone := time.Date(2026, 10, 1, 20, 0, 0, 0, time.UTC)
	if cal.IsWorkday(inScheduleZone) {
		t.Fatal("business-timezone holiday override must win over schedule-timezone date")
	}

	// 20:00 UTC 的 10-02 是 UTC 周五，业务时区已是 10-03 周六。
	saturdayInBusiness := time.Date(2026, 10, 2, 20, 0, 0, 0, time.UTC)
	if billing.NewCalendar(nil).IsWorkday(saturdayInBusiness) {
		t.Fatal("weekday fallback must use business-timezone weekday")
	}

	// 端到端：调度时区 UTC 的工作日窗口（10:00-12:00）在业务时区节假日应判为非高峰。
	sched, err := billing.ParsePeakSchedule(`{"timezone":"UTC","windows":[{"workdays":true,"start":"09:00","end":"12:00"}]}`)
	if err != nil {
		t.Fatalf("parse schedule: %v", err)
	}
	holidayMorning := time.Date(2026, 10, 2, 2, 0, 0, 0, time.UTC) // 业务时区 10-02 10:00
	if peak, evaluable := billing.IsPeak(holidayMorning, sched, cal); !evaluable || peak {
		t.Fatalf("IsPeak on business holiday = (%v, %v), want (false, true)", peak, evaluable)
	}
}
