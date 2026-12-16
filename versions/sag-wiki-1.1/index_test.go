package wiki

import (
	"bytes"
	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"reflect"
	"testing"
)

func TestPersistentIndex(t *testing.T) {
	r := Plugin()
	ctx := t.Context()
	for _, match := range []string{"全部词项", "任一词项", "原文短语"} {
		in := sdk.Input{Documents: []sdk.Document{{ID: "a@1", Title: "价格", Body: "📘保修 PRICE\r\n价格 PRICE"}, {ID: "b@1", Body: "保修 价格\n"}}, Settings: []sdk.Setting{{Key: "match", Value: match}, {Key: "retention", Value: "跨启动复用"}}, Query: "重建索引", Index: &sdk.IndexTransfer{BuildOnly: true}}
		if hits, err := r.Invoke(ctx, in); err != nil || len(hits) != 0 || len(in.Index.Built) == 0 {
			t.Fatal(err)
		}
		raw := in.Index.Built
		for _, q := range []string{"保修 价格", "价格", "📘保修", "price", "无命中"} {
			in.Query = q
			in.Index = nil
			want, e := r.Invoke(ctx, in)
			if e != nil {
				t.Fatal(e)
			}
			in.Index = &sdk.IndexTransfer{Previous: raw}
			got, e := r.Invoke(ctx, in)
			if e != nil || !reflect.DeepEqual(got, want) || !in.Index.Reused || len(in.Index.Built) > 0 {
				t.Fatalf("reuse %s %v", q, e)
			}
			in.Index = &sdk.IndexTransfer{}
			if _, e = r.Invoke(ctx, in); e != nil || !bytes.Equal(in.Index.Built, raw) {
				t.Fatal("query-dependent bytes", e)
			}
		}
		bad := bytes.Clone(raw)
		bad[len(bad)-1] ^= 1
		for _, b := range [][]byte{bad, raw[:15], raw[:len(raw)-1]} {
			in.Index = &sdk.IndexTransfer{Previous: b}
			if _, e := r.Invoke(ctx, in); e == nil {
				t.Fatal("bad index")
			}
		}
		in.Index = &sdk.IndexTransfer{Previous: raw}
		in.Documents[0].ID = "a@2"
		if _, e := r.Invoke(ctx, in); e == nil {
			t.Fatal("version drift")
		}
	}
}
