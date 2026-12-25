package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"
)

const (
	maxDeskJSONRunes = 8192
	maxTitleRunes    = 256
	maxSubtitleRunes = 512
)

type DeskValue struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type DeskField struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Section  string   `json:"section"`
	Control  string   `json:"control"`
	Hint     string   `json:"hint"`
	Unit     string   `json:"unit"`
	Required bool     `json:"required"`
	Choices  []string `json:"choices"`
	Initial  string   `json:"initial"`
	Minimum  string   `json:"minimum"`
	Maximum  string   `json:"maximum"`
}

type DeskOutput struct {
	Style   string `json:"style"`
	Label   string `json:"label"`
	Content string `json:"content"`
	Detail  string `json:"detail"`
}

type DeskAction struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Confirm string `json:"confirm"`
	Status  string `json:"status"`
	Formal  bool   `json:"formal"`
}

type DeskPage struct {
	Key      string       `json:"key"`
	Title    string       `json:"title"`
	Guide    string       `json:"guide"`
	Noun     string       `json:"noun"`
	Start    string       `json:"start"`
	Fields   []DeskField  `json:"fields"`
	Actions  []DeskAction `json:"actions"`
	Settings []DeskField  `json:"settings"`
}

type DeskRecord struct {
	Action   string       `json:"action"`
	Page     string       `json:"page"`
	Title    string       `json:"title"`
	Subtitle string       `json:"subtitle"`
	Formal   bool         `json:"formal"`
	Status   string       `json:"status"`
	Values   []DeskValue  `json:"values"`
	Outputs  []DeskOutput `json:"outputs"`
}

type Values map[string]string

type Result struct {
	Title, Subtitle string
	Outputs         []DeskOutput
	Problems        Values
}

type Module struct {
	Templates []string
	Page      DeskPage
	Evaluate  func(action string, values Values) Result
}

var (
	installed  = map[string]Module{}
	nameRe     = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,63}$`)
	integerRe  = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})$`)
	moneyRe    = regexp.MustCompile(`^(0|[1-9][0-9]{0,6})(\.[0-9]{1,2})?$`)
	ErrInvalid = errors.New("unrecognized or invalid business definition")
)

func normalizeModule(m Module) (Module, error) {
	if !nameRe.MatchString(m.Page.Key) || len(m.Templates) == 0 || len(m.Page.Fields) == 0 || len(m.Page.Actions) == 0 || m.Evaluate == nil {
		return Module{}, ErrInvalid
	}
	m.Page.Fields = slices.Clone(m.Page.Fields)
	if m.Page.Settings == nil {
		m.Page.Settings = []DeskField{}
	} else {
		m.Page.Settings = slices.Clone(m.Page.Settings)
	}
	m.Page.Actions = slices.Clone(m.Page.Actions)
	m.Templates = slices.Clone(m.Templates)

	keys := map[string]bool{"settings": true}
	for _, a := range m.Page.Actions {
		if !nameRe.MatchString(a.Key) || keys[a.Key] {
			return Module{}, ErrInvalid
		}
		keys[a.Key] = true
	}
	for _, fields := range [][]DeskField{m.Page.Fields, m.Page.Settings} {
		used := map[string]bool{}
		for i := range fields {
			f := &fields[i]
			if !nameRe.MatchString(f.Key) || used[f.Key] {
				return Module{}, ErrInvalid
			}
			used[f.Key] = true
			if f.Choices == nil {
				f.Choices = []string{}
			} else {
				f.Choices = slices.Clone(f.Choices)
			}
			selectField := f.Control == "choice" || f.Control == "segments" || f.Control == "grid"
			if selectField != (len(f.Choices) > 0) {
				return Module{}, ErrInvalid
			}
			opts := map[string]bool{}
			for _, opt := range f.Choices {
				if opts[opt] || strings.TrimSpace(opt) == "" {
					return Module{}, ErrInvalid
				}
				opts[opt] = true
			}
			if f.Control == "slider" || f.Control == "number" {
				lo, err := strconv.Atoi(f.Minimum)
				hi, err2 := strconv.Atoi(f.Maximum)
				if err != nil || err2 != nil || lo < 0 || hi < lo || hi > 999999999 {
					return Module{}, ErrInvalid
				}
			}
			if f.Initial != "" && !validField(*f, f.Initial) {
				return Module{}, ErrInvalid
			}
		}
	}
	if _, err := json.Marshal(m.Page); err != nil {
		return Module{}, err
	}
	return m, nil
}

func Register(m Module) {
	normalized, err := normalizeModule(m)
	if err != nil {
		panic(err)
	}
	for _, template := range normalized.Templates {
		if !nameRe.MatchString(template) || installed[template].Evaluate != nil {
			panic(ErrInvalid)
		}
		installed[template] = normalized
	}
}

func Lookup(template string) (Module, bool) {
	m, ok := installed[template]
	return m, ok
}

func (m Module) Action(key string) (DeskAction, bool) {
	if key == "settings" && len(m.Page.Settings) > 0 {
		return DeskAction{Key: key, Status: "已设置", Label: "设置", Confirm: "保存设置"}, true
	}
	for _, a := range m.Page.Actions {
		if a.Key == key {
			return a, true
		}
	}
	return DeskAction{}, false
}

func validField(f DeskField, s string) bool {
	if s == "" {
		return !f.Required
	}
	if !utf8.ValidString(s) || strings.IndexFunc(s, func(c rune) bool {
		return unicode.Is(unicode.Cf, c) || unicode.IsControl(c) && !(f.Control == "memo" && c == '\n')
	}) >= 0 {
		return false
	}
	switch f.Control {
	case "money":
		return moneyRe.MatchString(s)
	case "short":
		return utf8.RuneCountInString(s) <= 80
	case "memo":
		return utf8.RuneCountInString(s) <= 1000
	case "grid", "choice", "segments":
		return slices.Contains(f.Choices, s)
	case "slider", "number":
		n, err := strconv.Atoi(s)
		lo, _ := strconv.Atoi(f.Minimum)
		hi, _ := strconv.Atoi(f.Maximum)
		return err == nil && integerRe.MatchString(s) && lo <= n && n <= hi
	case "date":
		_, err := time.Parse("2006-01-02", s)
		return err == nil
	}
	return false
}

// Build deterministically validates input fields in canonical server order and
// evaluates the target action without accessing external state.
func (m Module) Build(key string, input []DeskValue) (out DeskRecord, issues []DeskValue, err error) {
	action, ok := m.Action(key)
	if !ok {
		return out, nil, ErrInvalid
	}
	fields := m.Page.Fields
	if key == "settings" {
		fields = m.Page.Settings
	}
	if len(input) > len(fields) {
		return out, nil, ErrInvalid
	}
	values := Values{}
	for _, v := range input {
		if _, exists := values[v.Key]; exists {
			return out, nil, ErrInvalid
		}
		values[v.Key] = strings.TrimSpace(v.Value)
	}
	issues = []DeskValue{}
	out.Values = []DeskValue{}
	out.Page = m.Page.Key
	out.Action = key
	out.Status = action.Status
	out.Formal = action.Formal
	for _, f := range fields {
		s := values[f.Key]
		if !validField(f, s) {
			msg := "请检查" + f.Label
			if s == "" {
				msg = "请填写" + f.Label
			} else if f.Control == "money" {
				msg = "请填写非负金额，最多两位小数"
			} else if f.Control == "number" || f.Control == "slider" {
				msg = "请输入 " + f.Minimum + " 至 " + f.Maximum + " 的整数"
			}
			issues = append(issues, DeskValue{Key: f.Key, Value: msg})
		}
		out.Values = append(out.Values, DeskValue{Key: f.Key, Value: s})
		delete(values, f.Key)
	}
	if len(values) != 0 {
		return out, nil, ErrInvalid
	}
	if len(issues) > 0 {
		out.Outputs = []DeskOutput{}
		return out, issues, nil
	}
	for _, v := range out.Values {
		values[v.Key] = v.Value
	}
	if key == "settings" {
		out.Title = "下次录入的默认值"
		out.Outputs = []DeskOutput{}
		return out, issues, nil
	}
	computed := m.Evaluate(key, values)
	for _, f := range fields {
		if msg := computed.Problems[f.Key]; msg != "" {
			issues = append(issues, DeskValue{Key: f.Key, Value: msg})
		}
	}
	if len(issues) != len(computed.Problems) {
		return out, nil, ErrInvalid
	}
	if len(issues) > 0 {
		out.Outputs = []DeskOutput{}
		return out, issues, nil
	}
	if len(computed.Outputs) == 0 || len(computed.Outputs) > 12 || strings.TrimSpace(computed.Title) == "" {
		return out, nil, ErrInvalid
	}
	out.Title = computed.Title
	out.Subtitle = computed.Subtitle
	out.Outputs = computed.Outputs
	return out, issues, nil
}

type deskPageOutput struct {
	Found    bool   `json:"found"`
	PageKey  string `json:"pageKey"`
	PageJSON string `json:"pageJson"`
}

func handleDeskPage(_ context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req struct {
		TemplateKey *string `json:"templateKey"`
	}
	if err := sdk.DecodeStrict(input, &req); err != nil || req.TemplateKey == nil {
		return nil, ErrInvalid
	}
	if utf8.RuneCountInString(*req.TemplateKey) > 64 {
		return nil, ErrInvalid
	}
	m, ok := Lookup(*req.TemplateKey)
	if !ok {
		return json.Marshal(deskPageOutput{Found: false, PageKey: "", PageJSON: ""})
	}
	pageRaw, err := json.Marshal(m.Page)
	if err != nil || utf8.RuneCount(pageRaw) > maxDeskJSONRunes {
		return nil, ErrInvalid
	}
	return json.Marshal(deskPageOutput{
		Found:    true,
		PageKey:  m.Page.Key,
		PageJSON: string(pageRaw),
	})
}

type deskEvaluateOutput struct {
	Valid       bool   `json:"valid"`
	PageKey     string `json:"pageKey"`
	ActionKey   string `json:"actionKey"`
	Status      string `json:"status"`
	Formal      bool   `json:"formal"`
	Title       string `json:"title"`
	Subtitle    string `json:"subtitle"`
	ValuesJSON  string `json:"valuesJson"`
	OutputsJSON string `json:"outputsJson"`
	IssuesJSON  string `json:"issuesJson"`
}

func handleDeskEvaluate(_ context.Context, input json.RawMessage) (json.RawMessage, error) {
	var req struct {
		TemplateKey *string `json:"templateKey"`
		ActionKey   *string `json:"actionKey"`
		ValuesJSON  *string `json:"valuesJson"`
	}
	if err := sdk.DecodeStrict(input, &req); err != nil || req.TemplateKey == nil || req.ActionKey == nil || req.ValuesJSON == nil {
		return nil, ErrInvalid
	}
	if utf8.RuneCountInString(*req.TemplateKey) > 64 || utf8.RuneCountInString(*req.ActionKey) > 64 || utf8.RuneCountInString(*req.ValuesJSON) > maxDeskJSONRunes {
		return nil, ErrInvalid
	}
	m, ok := Lookup(*req.TemplateKey)
	if !ok {
		return nil, ErrInvalid
	}
	var wireValues []struct {
		Key   *string `json:"key"`
		Value *string `json:"value"`
	}
	if err := sdk.DecodeStrict([]byte(*req.ValuesJSON), &wireValues); err != nil || wireValues == nil {
		return nil, ErrInvalid
	}
	deskValues := make([]DeskValue, len(wireValues))
	for i, item := range wireValues {
		if item.Key == nil || item.Value == nil {
			return nil, ErrInvalid
		}
		deskValues[i] = DeskValue{Key: *item.Key, Value: *item.Value}
	}
	record, issues, err := m.Build(*req.ActionKey, deskValues)
	if err != nil {
		return nil, err
	}
	if record.Values == nil {
		record.Values = []DeskValue{}
	}
	if record.Outputs == nil {
		record.Outputs = []DeskOutput{}
	}
	if issues == nil {
		issues = []DeskValue{}
	}
	valuesRaw, err := json.Marshal(record.Values)
	if err != nil || utf8.RuneCount(valuesRaw) > maxDeskJSONRunes {
		return nil, ErrInvalid
	}
	outputsRaw, err := json.Marshal(record.Outputs)
	if err != nil || utf8.RuneCount(outputsRaw) > maxDeskJSONRunes {
		return nil, ErrInvalid
	}
	issuesRaw, err := json.Marshal(issues)
	if err != nil || utf8.RuneCount(issuesRaw) > maxDeskJSONRunes {
		return nil, ErrInvalid
	}
	if utf8.RuneCountInString(record.Title) > maxTitleRunes || utf8.RuneCountInString(record.Subtitle) > maxSubtitleRunes {
		return nil, ErrInvalid
	}
	return json.Marshal(deskEvaluateOutput{
		Valid:       len(issues) == 0,
		PageKey:     record.Page,
		ActionKey:   record.Action,
		Status:      record.Status,
		Formal:      record.Formal,
		Title:       record.Title,
		Subtitle:    record.Subtitle,
		ValuesJSON:  string(valuesRaw),
		OutputsJSON: string(outputsRaw),
		IssuesJSON:  string(issuesRaw),
	})
}
