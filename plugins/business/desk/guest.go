package main

import (
	"fmt"
	"strconv"
	"strings"
)

func init() {
	Register(Module{
		Templates: []string{"guest.v1"},
		Page: DeskPage{
			Key: "guest.v1", Title: "读书会分桌", Guide: "按新人、熟客和桌位生成混坐方案。人数不含工作人员。", Noun: "分桌方案", Start: "填写本场人数与场地条件",
			Fields: []DeskField{
				{Key: "newcomers", Section: "参与人数", Label: "新人", Control: "number", Hint: "首次参加的人数", Unit: "人", Required: true, Initial: "13", Minimum: "0", Maximum: "200"},
				{Key: "regulars", Section: "参与人数", Label: "熟客", Control: "number", Hint: "愿意帮助新人参与讨论的熟客", Unit: "人", Required: true, Initial: "7", Minimum: "0", Maximum: "200"},
				{Key: "tables", Section: "场地与带桌", Label: "可用桌数", Control: "number", Hint: "现场实际可使用的桌数", Unit: "桌", Required: true, Initial: "5", Minimum: "1", Maximum: "50"},
				{Key: "capacity", Section: "场地与带桌", Label: "每桌人数上限", Control: "slider", Hint: "所有桌采用相同上限", Unit: "人", Required: true, Initial: "6", Minimum: "4", Maximum: "8"},
				{Key: "mode", Section: "场地与带桌", Label: "带桌方式", Control: "grid", Hint: "每桌至少安排对应数量的熟客，优先少开桌，再均衡人数", Required: true, Choices: []string{"单熟客带桌", "双熟客带桌"}, Initial: "单熟客带桌"},
			},
			Actions: []DeskAction{
				{Key: "draft", Label: "试算分桌", Confirm: "保存分桌草稿", Status: "草稿", Formal: false},
				{Key: "seat", Label: "确认分桌", Confirm: "采用本次分桌方案", Status: "已确认", Formal: true},
			},
		},
		Evaluate: guestEvaluate,
	})
}

func guestEvaluate(action string, values Values) Result {
	if action != "draft" && action != "seat" {
		return Result{Title: "操作未识别", Problems: Values{"action": "请选择试算或确认分桌"}}
	}
	read := func(key string) int { n, _ := strconv.Atoi(values[key]); return n }
	newcomers, regulars := read("newcomers"), read("regulars")
	tables, capacity := read("tables"), read("capacity")
	total := newcomers + regulars
	if total == 0 {
		return Result{Title: "尚无参与者", Problems: Values{"newcomers": "新人和熟客合计至少为 1 人"}}
	}
	minimum := 1
	switch values["mode"] {
	case "单熟客带桌":
	case "双熟客带桌":
		minimum = 2
	default:
		return Result{Title: "带桌方式无效", Problems: Values{"mode": "请选择一种带桌方式"}}
	}
	needed := (total + capacity - 1) / capacity
	if needed > tables {
		return Result{Title: "桌位不足", Problems: Values{"tables": fmt.Sprintf("至少需要 %d 桌，请增加 %d 桌或调整每桌上限", needed, needed-tables)}}
	}
	if regulars < needed*minimum {
		return Result{Title: "熟客不足以带桌", Problems: Values{"regulars": fmt.Sprintf("%d 桌至少需要 %d 位熟客，当前缺 %d 位，请补足熟客或调整带桌方式、每桌上限", needed, needed*minimum, needed*minimum-regulars)}}
	}
	old := make([]int, needed)
	fresh := make([]int, needed)
	for i := 0; i < regulars; i++ {
		old[i%needed]++
	}
	for i := 0; i < newcomers; i++ {
		pick := 0
		for j := 1; j < needed; j++ {
			if old[j]+fresh[j] < old[pick]+fresh[pick] {
				pick = j
			}
		}
		fresh[pick]++
	}
	lines := make([]string, 0, needed)
	for i := 0; i < needed; i++ {
		lines = append(lines, fmt.Sprintf("第 %d 桌 · 新人 %d 人，熟客 %d 人，共 %d 人，空位 %d 个", i+1, fresh[i], old[i], fresh[i]+old[i], capacity-fresh[i]-old[i]))
	}
	decision := fmt.Sprintf("启用 %d 桌，保留 %d 桌不用，共 %d 人，启用桌剩余 %d 个座位。", needed, tables-needed, total, needed*capacity-total)
	title := "分桌草稿"
	if action == "seat" {
		title = "分桌已确认"
	}
	report := title + "\n" + values["mode"] + "\n" + decision + "\n" + strings.Join(lines, "\n")
	return Result{Title: title, Subtitle: decision, Outputs: []DeskOutput{
		{Style: "bar", Label: "启用桌座位利用率", Content: strconv.Itoa((total*100 + needed*capacity/2) / (needed * capacity)), Detail: fmt.Sprintf("%d 人 / %d 个座位，四舍五入", total, needed*capacity)},
		{Style: "list", Label: "逐桌安排", Content: strings.Join(lines, "\n"), Detail: "熟客尽量均分，新人逐人补入当前人数最少的桌，并列时优先桌号小的桌"},
		{Style: "copy", Label: "复制现场分桌单", Content: report, Detail: "确认仅生成本次分桌单，供现场按桌号执行"},
	}}
}
