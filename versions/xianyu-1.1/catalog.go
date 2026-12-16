// Package xianyu declares a local listing and inventory application. It has
// no access to the platform account or to the workspace database.
package xianyu

import (
	"context"
	_ "embed"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	wire "github.com/abworks-dev/aboard-host/pluginsdk/process"
)

//go:embed catalog.go
var source []byte

func field(id, label, kind string, required bool) sdk.BusinessField {
	return sdk.BusinessField{ID: id, Label: label, Kind: kind, Required: required, Indexed: kind != "image", Choices: []string{}}
}

func Plugin() sdk.Retriever {
	name := field("name", "分类名称", "text", true)
	name.Unique = true
	category := field("category", "所属分类", "relation", true)
	category.Relation = "categories"
	product := field("product", "关联商品", "relation", true)
	product.Relation, product.Unique = "products", true
	state := field("status", "商品状态", "choice", true)
	state.Choices = []string{"待上架", "在售", "已售出", "已下架"}
	condition := field("condition", "成色", "choice", true)
	condition.Choices = []string{"全新", "几乎全新", "轻微使用", "明显使用"}
	spec := sdk.BusinessSpec{
		Tables: []sdk.BusinessTable{
			{ID: "categories", Label: "分类", KeyLabel: "分类编号", Fields: []sdk.BusinessField{name, field("note", "分类说明", "text", false)}},
			{ID: "products", Label: "商品", KeyLabel: "商品编号", Fields: []sdk.BusinessField{
				field("title", "商品名称", "text", true), category, field("price", "标价", "money", true), state, condition,
				field("listed", "上架日期", "date", false), field("photo", "商品图片", "image", false), field("note", "商品备注", "text", false),
			}},
			{ID: "inventory", Label: "库存", KeyLabel: "库存编号", Fields: []sdk.BusinessField{
				product, field("quantity", "可售数量", "integer", true), field("bin", "存放位置", "text", false), field("checked", "盘点日期", "date", true),
			}},
		},
		Commands: []sdk.BusinessCommand{
			{ID: "publish", Label: "本地上架", Table: "products", Field: "status", From: []string{"待上架", "已下架"}, To: "在售"},
			{ID: "withdraw", Label: "本地下架", Table: "products", Field: "status", From: []string{"在售"}, To: "已下架"},
			{ID: "sold", Label: "标为已售出", Table: "products", Field: "status", From: []string{"在售"}, To: "已售出"},
		},
		Rules: []sdk.BusinessRule{
			{ID: "low_stock", Label: "库存不足", Table: "inventory", Field: "quantity", Threshold: 2, Relation: "product", Command: "withdraw"},
		},
		Pages: []sdk.BusinessPage{
			{ID: "listings", Label: "商品列表", Table: "products", Kind: "list"},
			{ID: "categories", Label: "商品分类", Table: "categories", Kind: "list"},
			{ID: "stock", Label: "库存管理", Table: "inventory", Kind: "list"},
			{ID: "board", Label: "上架看板", Table: "products", Kind: "board", Group: "status"},
			{ID: "overview", Label: "商品统计", Table: "products", Kind: "chart", Group: "status"},
			{ID: "operations", Label: "经营概览", Table: "products", Kind: "dashboard", Group: "status", Blocks: []sdk.BusinessBlock{
				{Kind: "metrics", Title: "商品概况", Width: "full"},
				{Kind: "alerts", Title: "库存待办", Width: "half"},
				{Kind: "distribution", Title: "上架状态", Width: "half"},
				{Kind: "records", Title: "商品速览", Width: "half"},
				{Kind: "activity", Title: "最近操作", Width: "half"},
			}},
		},
	}
	m := sdk.Manifest{
		API: sdk.API, Package: sdk.Package{ID: "aboard.business.xianyu", Version: "1.1.0", Digest: wire.SHA(source)},
		Publisher: "abworks-dev", Source: "aboard-plugins/business/xianyu", License: "LicenseRef-Aboard", Platform: "windows-amd64",
		Slot: "knowledge", Provider: "xianyu.catalog", Contract: sdk.RetrievalContract, Label: "闲鱼商品管理",
		Description: "管理本地商品、分类和库存，支持库存预警、批量状态变更和经营概览。不会向闲鱼发布或同步。",
		Requires: []string{}, Fields: []sdk.Field{}, Contributions: []sdk.Contribution{},
		Extensions: sdk.Extensions{Format: sdk.BusinessFormat, Page: "闲鱼商品管理", KeyLabel: "编号", ValueLabel: "名称", ValueType: "text", Scope: "workspace", Node: "none", Tool: "none", Business: sdk.DefineBusiness(spec)},
	}
	// The installer uses the standard package handshake. The business runtime is declarative.
	return sdk.Retriever{Manifest: m, Search: func(ctx context.Context, in sdk.Input) ([]sdk.Match, error) {
		if in.Query != "probe" || len(in.Documents) != 1 || in.Documents[0].ID != "probe@1" || in.Documents[0].Body != "probe" {
			return nil, sdk.ErrConfig
		}
		return []sdk.Match{}, ctx.Err()
	}}
}
