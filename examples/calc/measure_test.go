package calc

import (
	sdk "github.com/abworks-dev/aboard-host/pluginsdk"
	"testing"
)

func TestMeasuresAndCalendar(t *testing.T) {
	for input, want := range map[string]string{
		"convert(1,GiB,MB)": "16777216/15625", "convert(3*1024,KiB,MiB)": "3", "convert(1,Mb,MB)": "1/8", "convert(1,wk,h)": "168", "convert(1,mi,ft)": "5280", "convert(96,px,in)": "1", "convert(1,lb,oz)": "16", "convert(1,turn,grad)": "400", "convert(-40,F,C)": "-40", "convert(32,F,K)": "5463/20", "convert(273.15,K,F)": "32", "convert(1,m,s)": "domain", "convert(1,mb,B)": "domain", "convert(1/0,kg,g)": "divisionByZero",
		"days(20240228,20240301)": "2", "days(20250101,20240101)": "-366", "adddays(20240301,-1)": "20240229", "addmonths(20240131,1)": "20240229", "addyears(20240229,1)": "20250228", "addmonths(20240331,-1)": "20240229", "weekday(20240101)": "1", "isoweek(20210101)": "53", "yearday(20241231)": "366", "unix(19700101)": "0", "adddays(20230229,1)": "domain", "adddays(99991231,1)": "domain", "adddays(20240101,0.1)": "domain", "days(10101,99991231)": "3652058", "days(20200101)": "syntax",
	} {
		t.Run(input, func(t *testing.T) {
			out, e := Plugin().Invoke(t.Context(), sdk.Expression{Expression: input, Places: 10})
			if e != nil || out.Code == "ok" && out.Exact != want || out.Code != "ok" && out.Code != want {
				t.Fatalf("%+v %v", out, e)
			}
		})
	}
}
