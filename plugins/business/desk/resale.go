package main

import (
	"fmt"
	"strconv"
	"strings"
)

func init() {
	shipping := DeskField{Key: "shipping", Label: "我承担的运费", Control: "money", Unit: "元", Section: "定价", Initial: "0", Required: true}
	target := DeskField{Key: "profit", Label: "想赚的金额", Control: "money", Unit: "元", Section: "定价", Initial: "100", Required: true}
	Register(Module{
		Templates: []string{"xianyu.v1", "xianyu.v2"},
		Page: DeskPage{
			Key: "market.listing.v1", Title: "数码上架台", Guide: "记下验机情况，算清每一笔费用，准备一份可以直接复制到闲鱼的商品介绍。", Noun: "商品", Start: "录入商品",
			Settings: []DeskField{shipping, target},
			Fields: []DeskField{
				{Key: "model", Section: "商品信息", Label: "品牌与型号", Control: "short", Required: true, Hint: "例如 iPhone 14 Pro 256GB 暗紫色"},
				{Key: "condition", Section: "商品信息", Label: "成色", Control: "segments", Choices: []string{"近全新", "轻微使用痕迹", "明显磨损", "待维修"}, Required: true},
				{Key: "inspection", Section: "商品信息", Label: "功能检查", Control: "choice", Required: true, Choices: []string{"尚未检测", "已测功能正常", "存在功能问题"}, Initial: "尚未检测"},
				{Key: "defects", Section: "商品信息", Label: "瑕疵与维修情况", Control: "memo", Hint: "如实写明磕碰、维修或未检测的部分。确认没有瑕疵可填“无”。", Required: true},
				{Key: "delivery", Section: "商品信息", Label: "配送方式", Hint: "运费只参与核价。要向买家承诺包邮，请在这里选择包邮。", Control: "segments", Choices: []string{"包邮", "买家付运费", "仅限自提", "另行商议"}, Initial: "另行商议"},
				{Key: "extras", Section: "商品信息", Label: "随附配件", Control: "short", Hint: "如原盒、充电线"},
				{Key: "cost", Section: "定价", Label: "收购成本", Control: "money", Unit: "元", Required: true},
				shipping,
				{Key: "fees", Section: "定价", Label: "其他预计费用", Control: "money", Hint: "平台服务费、包装费等，请按自己的情况填写", Unit: "元", Required: true, Initial: "0"},
				target,
				{Key: "asking", Section: "定价", Label: "准备标价", Control: "money", Unit: "元", Hint: "留空时按目标利润计算，也可自行输入"},
			},
			Actions: []DeskAction{
				{Key: "draft", Label: "核对草稿", Status: "草稿", Confirm: "确认保存草稿"},
				{Key: "approve", Label: "核价并生成文案", Status: "已定稿", Confirm: "确认定稿", Formal: true},
			},
		},
		Evaluate: resaleEvaluate,
	})
}

func cents(value string) int64 {
	whole, decimal, _ := strings.Cut(value, ".")
	n, _ := strconv.ParseInt(whole+(decimal+"00")[:2], 10, 64)
	return n
}

func yuan(n int64) string {
	if n < 0 {
		return "−" + yuan(-n)
	}
	if n%100 == 0 {
		return fmt.Sprintf("¥%d", n/100)
	}
	return fmt.Sprintf("¥%d.%02d", n/100, n%100)
}

func resaleEvaluate(_ string, v Values) Result {
	if v["defects"] == "无" && (v["condition"] == "待维修" || v["inspection"] == "存在功能问题" || v["condition"] == "明显磨损") {
		return Result{Problems: Values{"defects": "请说明已发现的问题，避免买家误解"}}
	}
	cost, shipping, fees, target := cents(v["cost"]), cents(v["shipping"]), cents(v["fees"]), cents(v["profit"])
	floor := cost + shipping + fees
	ask := floor + target
	if v["asking"] != "" {
		ask = cents(v["asking"])
	}
	if ask <= 0 || ask > 999999999 {
		return Result{Problems: Values{"asking": "请填写大于 0 且不超过 9,999,999.99 元的标价"}}
	}
	net := ask - floor
	outputs := []DeskOutput{
		{Style: "metric", Label: "准备标价", Content: yuan(ask), Detail: "买家看到的价格"},
		{Style: "metric", Label: "预计利润", Content: yuan(net), Detail: "只扣除本次填写的费用"},
		{Style: "metric", Label: "保本价", Content: yuan(floor), Detail: fmt.Sprintf("成本 %s + 运费 %s + 其他 %s", yuan(cost), yuan(shipping), yuan(fees))},
	}
	if net < target {
		msg := "比目标少赚 " + yuan(target-net)
		if net < 0 {
			msg = "预计亏损 " + yuan(-net)
		}
		outputs = append(outputs, DeskOutput{Style: "warning", Label: msg, Content: "若要达到利润目标，建议标价至少 " + yuan(floor+target) + "。请核实后再决定是否定稿。"})
	}
	desc := []string{v["model"] + " · " + v["condition"], "功能检查 · " + v["inspection"], "瑕疵与维修 · " + v["defects"]}
	if v["extras"] != "" {
		desc = append(desc, "随附配件 · "+v["extras"])
	}
	if v["delivery"] != "" {
		desc = append(desc, "配送方式 · "+v["delivery"])
	}
	desc = append(desc, "售价 "+yuan(ask))
	outputs = append(outputs, DeskOutput{Style: "copy", Label: "给买家的商品介绍", Content: strings.Join(desc, "\n"), Detail: "只复制这段文字。定稿后仍需自行前往闲鱼发布。"})
	return Result{Title: v["model"], Subtitle: v["condition"] + " · " + yuan(ask), Outputs: outputs}
}
