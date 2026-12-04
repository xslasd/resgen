package generator

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"text/template"
	"unicode"

	"github.com/xslasd/resgen/internal/config"
	"github.com/xslasd/resgen/internal/parser"

	"golang.org/x/tools/imports"
)

const Version = "v0.7.8"

//go:embed templates/engine.tmpl
var engineTmpl string

//go:embed templates/module.tmpl
var moduleTmpl string

//go:embed templates/api.html
var apiHtmlTmpl string

func formatTagName(name, strategy string) string {
	switch strategy {
	case "snake":
		return toSnakeCase(name)
	case "camel":
		return toCamelCase(name)
	case "lower":
		return strings.ToLower(name)
	default:
		return name
	}
}

func toSnakeCase(s string) string {
	var res []rune
	for i, r := range s {
		if unicode.IsUpper(r) && i > 0 {
			res = append(res, '_')
		}
		res = append(res, unicode.ToLower(r))
	}
	return string(res)
}

func toCamelCase(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

// resolveTagAlias 将 MIME 或协议别名解析为对应的 Tag 别名 (例如 multipart -> form)
func resolveTagAlias(raw string, conf *config.Config) string {
	defaultCType := "json"
	if conf != nil && conf.Generator.DefaultContentType != "" {
		defaultCType = conf.Generator.DefaultContentType
	}
	if raw == "" {
		raw = defaultCType
	}
	rawLower := strings.ToLower(raw)
	if rawLower == "multipart" || rawLower == "multipart/form-data" {
		return "form"
	}
	if rawLower == "form" || rawLower == "application/x-www-form-urlencoded" {
		return "form"
	}
	if rawLower == "json" || rawLower == "application/json" {
		return "json"
	}
	if rawLower == "xml" || rawLower == "application/xml" {
		return "xml"
	}
	if rawLower == "yaml" || rawLower == "application/x-yaml" {
		return "yaml"
	}
	if rawLower == "toml" || rawLower == "application/toml" {
		return "toml"
	}
	if conf != nil {
		for alias, spec := range conf.Generator.ContentTypes {
			if strings.EqualFold(alias, raw) || strings.EqualFold(spec.MIME, raw) {
				if spec.Tag != "" {
					return spec.Tag
				}
				return alias
			}
		}
	}
	return rawLower
}

// getContentTypeCase 根据 ContentType/MIME 获取其专属的 Case 风格 (未指定则回退到 default_case，再未指定回退到 snake)
func getContentTypeCase(conf *config.Config, ctypes ...string) string {
	defaultCase := "snake"
	if conf != nil && conf.Generator.DefaultCase != "" {
		defaultCase = conf.Generator.DefaultCase
	}
	if conf == nil {
		return defaultCase
	}
	for _, raw := range ctypes {
		if raw == "" {
			continue
		}
		alias := resolveTagAlias(raw, conf)
		if spec, ok := conf.Generator.ContentTypes[alias]; ok && spec.Case != "" {
			return spec.Case
		}
		if spec, ok := conf.Generator.ContentTypes[raw]; ok && spec.Case != "" {
			return spec.Case
		}
	}
	// 查找全局默认 ContentType 对应的 Case
	if defAlias := resolveTagAlias(conf.Generator.DefaultContentType, conf); defAlias != "" {
		if spec, ok := conf.Generator.ContentTypes[defAlias]; ok && spec.Case != "" {
			return spec.Case
		}
	}
	return defaultCase
}

var (
	initialismsMu     sync.RWMutex
	customInitialisms = make(map[string]string)
	commonInitialisms = map[string]bool{
		"API":   true,
		"ASCII": true,
		"CPU":   true,
		"CSS":   true,
		"DNS":   true,
		"EOF":   true,
		"GUID":  true,
		"HTML":  true,
		"HTTP":  true,
		"HTTPS": true,
		"ID":    true,
		"IP":    true,
		"JSON":  true,
		"QPS":   true,
		"RAM":   true,
		"RPC":   true,
		"SLA":   true,
		"SMTP":  true,
		"SQL":   true,
		"SSH":   true,
		"TCP":   true,
		"TLS":   true,
		"TTL":   true,
		"UDP":   true,
		"UI":    true,
		"UID":   true,
		"UUID":  true,
		"URI":   true,
		"URL":   true,
		"UTF8":  true,
		"VM":    true,
		"XML":   true,
		"XMPP":  true,
		"XSRF":  true,
		"XSS":   true,
		"GID":   true,
	}
)

// capitalize 将字符串转换为遵循 Go 命名规范的 PascalCase，同时剥离可能的 @ 前缀
func capitalize(s string) string {
	s = strings.TrimPrefix(s, "@")
	if s == "" {
		return ""
	}
	parts := strings.Split(s, "_")
	var res string
	initialismsMu.RLock()
	defer initialismsMu.RUnlock()
	for _, p := range parts {
		if p == "" {
			continue
		}
		upper := strings.ToUpper(p)
		if exact, ok := customInitialisms[upper]; ok {
			res += exact
		} else if commonInitialisms[upper] {
			res += upper
		} else {
			r := []rune(p)
			r[0] = unicode.ToUpper(r[0])
			res += string(r)
		}
	}
	return res
}

// resolveComment 合并上方文档注释与行尾尾随注释
func resolveComment(doc, trailingDoc string) string {
	if doc != "" && trailingDoc != "" {
		return doc + "\n" + trailingDoc
	}
	if doc != "" {
		return doc
	}
	return trailingDoc
}

// metaGet 从 MetaEntry 列表中按 key 查找字符串值（不区分大小写）
func metaGet(entries []parser.MetaEntry, key string) (string, bool) {
	for _, e := range entries {
		if strings.EqualFold(e.Key, key) {
			if e.Value.Str != nil {
				return *e.Value.Str, true
			}
			if e.Value.Int != nil {
				return fmt.Sprintf("%d", *e.Value.Int), true
			}
		}
	}
	return "", false
}

// metaGetSeal 从 MetaEntry 列表中提取 seal 元数据（支持裸名或带泛型实参，如 CipherWrap<LoginReq>）
func metaGetSeal(entries []parser.MetaEntry) (envName string, typeArgs []parser.TypeRef, found bool) {
	for _, e := range entries {
		if strings.EqualFold(e.Key, "seal") {
			found = true
			if e.Value.Generic != nil {
				envName = e.Value.Generic.Name
				typeArgs = e.Value.Generic.Args
			} else if e.Value.Str != nil {
				envName = *e.Value.Str
			}
			return
		}
	}
	return "", nil, false
}

// extractAliasDirective 从指令列表中提取 @alias("别名") 的自定义字段/参数别名
func extractAliasDirective(directives []parser.DirectiveUsage) string {
	for _, d := range directives {
		if strings.EqualFold(d.Name, "alias") {
			if len(d.Args) > 0 {
				arg := d.Args[0]
				if arg.Value.String != nil {
					return *arg.Value.String
				}
				if arg.Value.Ident != nil {
					return *arg.Value.Ident
				}
			}
			for _, m := range d.Meta {
				if strings.EqualFold(m.Key, "name") || strings.EqualFold(m.Key, "alias") {
					return m.Value.MetaStr()
				}
			}
		}
	}
	return ""
}

// metaGetInt 从 MetaEntry 列表中按 key 查找整数值（不区分大小写）
func metaGetInt(entries []parser.MetaEntry, key string) (int, bool) {
	for _, e := range entries {
		if strings.EqualFold(e.Key, key) {
			if e.Value.Int != nil {
				return int(*e.Value.Int), true
			}
		}
	}
	return 0, false
}

// metaGetBool 从 MetaEntry 列表中按 key 查找布尔值（不区分大小写）
func metaGetBool(entries []parser.MetaEntry, key string) (bool, bool) {
	for _, e := range entries {
		if strings.EqualFold(e.Key, key) {
			if e.Value.Str != nil {
				v := strings.ToLower(*e.Value.Str)
				return v == "true", true
			}
		}
	}
	return false, false
}

// ToGoType 将 DSL 的类型引用转换为 Go 类型字符串
func ToGoType(t parser.TypeRef, conf *config.Config, extraImports *[]string, context string, modelMap map[string]*ModelInfo) string {

	if conf != nil && conf.Scalars != nil {
		if mapping, ok := conf.Scalars[t.Name]; ok && mapping.Model != "" {
			rawType := mapping.Model
			if conf.Generator.ScalarStyle != "direct" && mapping.Target != "" {
				rawType = mapping.Target
			}
			goBaseType, importPath := parseCustomType(rawType)
			if importPath != "" && extraImports != nil {
				addImport(extraImports, importPath)
			}
			return applyTypeModifiers(goBaseType, t)
		}
	}

	goBaseType := t.Name
	switch t.Name {
	case "String":
		goBaseType = "string"
	case "Int":
		goBaseType = "int"
	case "Float":
		goBaseType = "float64"
	case "Boolean":
		goBaseType = "bool"
	case "File":
		if strings.HasSuffix(context, ".Return") || strings.HasSuffix(context, ".InnerReturn") || strings.HasSuffix(context, ".DynamicReturn") {
			goBaseType = "*LocalFileDownload"
		} else {
			goBaseType = "*multipart.FileHeader"
		}
	case "Any", "Field":
		goBaseType = "any"
	}

	if len(t.TypeArgs) > 0 {
		isWrapper := false
		if modelMap != nil {
			if m, ok := modelMap[t.Name]; ok && m.IsWrapper {
				isWrapper = true
			}
		}

		if !isWrapper {
			var args []string
			for _, arg := range t.TypeArgs {
				args = append(args, ToGoType(arg, conf, extraImports, context, modelMap))
			}
			goBaseType += "[" + strings.Join(args, ", ") + "]"
		}
	}

	return applyTypeModifiers(goBaseType, t)
}

func formatTypeRef(t parser.TypeRef) string {
	res := t.Name
	if len(t.TypeArgs) > 0 {
		var args []string
		for _, arg := range t.TypeArgs {
			args = append(args, formatTypeRef(arg))
		}
		res += "<" + strings.Join(args, ", ") + ">"
	}
	if t.ItemNotNull {
		res += "!"
	}
	depth := t.GetArrayDepth()
	for i := 0; i < depth; i++ {
		res = "[" + res + "]"
	}
	if depth > 0 && t.ArrNotNull {
		res += "!"
	}
	return res
}

func addImport(imports *[]string, path string) {
	for _, imp := range *imports {
		if imp == path {
			return
		}
	}
	*imports = append(*imports, path)
}

func parseCustomType(raw string) (typeName string, importPath string) {
	lastSlash := strings.LastIndex(raw, "/")
	if lastSlash == -1 {
		return raw, ""
	}
	lastDot := strings.LastIndex(raw, ".")
	if lastDot == -1 || lastDot < lastSlash {
		return raw[lastSlash+1:], raw
	}
	importPath = raw[:lastDot]
	typeName = raw[lastSlash+1:]
	return typeName, importPath
}

func applyTypeModifiers(base string, t parser.TypeRef) string {
	res := base
	if !t.ItemNotNull && t.Name != "File" && t.Name != "Any" && t.Name != "Field" && !strings.HasPrefix(res, "*") && !strings.Contains(res, "any") {
		res = "*" + res
	}
	depth := t.GetArrayDepth()
	if depth > 0 {
		for i := 0; i < depth; i++ {
			res = "[]" + res
		}
		if !t.ArrNotNull {
			res = "*" + res
		}
	}
	return res
}

type ModelField struct {
	Name                  string            `json:"name"`
	Doc                   string            `json:"doc,omitempty"`
	Type                  string            `json:"type"`
	GoType                string            `json:"-"`
	BaseGoType            string            `json:"-"`
	IsScalar              bool              `json:"-"`
	IsEnum                bool              `json:"-"`
	JSONName              string            `json:"jsonName"`
	Alias                 string            `json:"alias,omitempty"`
	OriginalType          string            `json:"originalType"`
	GoValue               string            `json:"value,omitempty"`
	Validators            []MetaInfo        `json:"validators,omitempty"`
	ItemValidators        []MetaInfo        `json:"itemValidators,omitempty"`
	Tag                   string            `json:"-"`
	Tags                  map[string]string `json:"tags,omitempty"`
	XMLName               string            `json:"-"`
	Source                string            `json:"-"` // Added: Path, Query, Header, Body
	RefModel              *ModelInfo        `json:"-"`
	GoTypeDTO             string            `json:"-"`
	IsArray               bool              `json:"-"`
	IsPointer             bool              `json:"-"`
	IsArrayElementPointer bool              `json:"-"`
	ScalarModel           string            `json:"-"`
	IsUnion               bool              `json:"isUnion"`
	UnionModel            *UnionInfo        `json:"-"`
	UnionParamExp         string            `json:"unionParamExp,omitempty"`
	UnionParamGoName      string            `json:"-"`
	IsPayload             bool              `json:"isPayload,omitempty"`
	PayloadArg            string            `json:"payloadArg,omitempty"`
	PayloadCodec          string            `json:"payloadCodec,omitempty"`
}

type ScalarInfo struct {
	Name     string `json:"name"`
	Doc      string `json:"doc,omitempty"`
	BaseType string `json:"baseType"`
	GoType   string `json:"goType"`
}

type UnionCaseInfo struct {
	IsDefault bool   `json:"isDefault"`
	Key       string `json:"key"`
	Type      string `json:"type"`
	GoType    string `json:"goType"`
}

type UnionInfo struct {
	Name      string          `json:"name"`
	Doc       string          `json:"doc,omitempty"`
	ParamName string          `json:"paramName"`
	Cases     []UnionCaseInfo `json:"cases"`
}

type EnumCaseInfo struct {
	Name     string `json:"name"`
	Doc      string `json:"doc,omitempty"`
	Value    string `json:"value"`
	IsString bool   `json:"isString"`
}

type EnumInfo struct {
	Name       string         `json:"name"`
	Doc        string         `json:"doc,omitempty"`
	Module     string         `json:"module,omitempty"`
	SourceFile string         `json:"sourceFile,omitempty"`
	BaseType   string         `json:"baseType"`
	BaseGoType string         `json:"-"`
	Cases      []EnumCaseInfo `json:"cases"`
}

type ModelInfo struct {
	Name       string       `json:"name"`
	Doc        string       `json:"doc,omitempty"`
	Module     string       `json:"module,omitempty"`
	SourceFile string       `json:"sourceFile,omitempty"`
	IsInput    bool         `json:"isInput"`
	IsWrapper  bool         `json:"isWrapper"`
	Readable   bool         `json:"readable,omitempty"`
	HasScalar  bool         `json:"-"`
	HasUnion   bool         `json:"-"`
	TypeParams []string     `json:"typeParams,omitempty"`
	Fields     []ModelField `json:"fields"`
}

func (m *ModelInfo) SealerGoType() string {
	if len(m.TypeParams) > 0 {
		return "*" + m.Name + "[any]"
	}
	return "*" + m.Name
}

func (m *ModelInfo) UnexportName() string {
	if len(m.Name) == 0 {
		return ""
	}
	return strings.ToLower(m.Name[:1]) + m.Name[1:]
}

type ModuleInfo struct {
	Name                  string       `json:"name"`
	Doc                   string       `json:"doc,omitempty"`
	Groups                []GroupInfo  `json:"groups"`
	Models                []*ModelInfo `json:"models"`
	Enums                 []*EnumInfo  `json:"enums"`
	SpecializedDecorators []MetaInfo   `json:"specializedDecorators,omitempty"`
}

type GroupInfo struct {
	Name               string       `json:"name"`
	Doc                string       `json:"doc,omitempty"`
	Path               string       `json:"path"`
	RequestDecorators  []MetaInfo   `json:"-"`
	InvokeDecorators   []MetaInfo   `json:"-"`
	ResponseDecorators []MetaInfo   `json:"-"`
	Endpoints          []MethodInfo `json:"endpoints"`
}

type MethodInfo struct {
	Name                string         `json:"name"`
	Doc                 string         `json:"doc,omitempty"`
	SourceFile          string         `json:"sourceFile,omitempty"`
	Method              string         `json:"method"`
	Path                string         `json:"path"`
	FullPath            string         `json:"fullPath"`
	InputName           string         `json:"inputName,omitempty"`
	InputGoType         string         `json:"inputGoType,omitempty"`
	IsInputPointer      bool           `json:"isInputPointer"`
	InputModel          *ModelInfo     `json:"-"`
	ReturnType          string         `json:"returnType"`
	ReturnModel         *ModelInfo     `json:"-"`
	InnerReturnModel    *ModelInfo     `json:"-"`
	ReturnTypeDSL       string         `json:"returnTypeDSL,omitempty"`
	InnerReturnType     string         `json:"innerReturnType,omitempty"`
	IsReturnWrapped     bool           `json:"isReturnWrapped"`
	IsReturnArray       bool           `json:"isReturnArray"`
	ReturnTypeBase      string         `json:"returnTypeBase,omitempty"`
	ErrorType           string         `json:"errorType,omitempty"`
	IsErrorWrapped      bool           `json:"isErrorWrapped"`
	ErrorTypeBase       string         `json:"errorTypeBase,omitempty"`
	IsNoWrap            bool           `json:"isNoWrap"`
	IsSuccessNoWrap     bool           `json:"isSuccessNoWrap"`
	IsDynamicStream     bool           `json:"-"`
	SuccessStatus       int            `json:"successStatus"`
	Permission          string         `json:"permission,omitempty"`
	RequestDecorators   []MetaInfo     `json:"-"`
	InvokeDecorators    []MetaInfo     `json:"-"`
	ResponseDecorators  []MetaInfo     `json:"-"`
	Args                []ArgumentInfo `json:"args,omitempty"`
	IsArgsWrapped       bool           `json:"isArgsWrapped"`
	ContentType         string         `json:"-"`
	RequestContentType  string         `json:"-"`
	ResponseContentType string         `json:"-"`
	ErrorContentType    string         `json:"-"`
	MimeType            string         `json:"contentType"`
	ResponseMimeType    string         `json:"responseContentType"`
	ErrorMimeType       string         `json:"errorContentType,omitempty"`
	ResponseRenderFunc  string         `json:"-"` // e.g. "Json", "Text"
	ErrorRenderFunc     string         `json:"-"` // e.g. "Json", "Text"
	HasValidation       bool           `json:"-"`
	HasScalar           bool           `json:"-"`
	HasInput            bool           `json:"-"`
	HasUnion            bool           `json:"-"`
	CustomBind          bool           `json:"-"`
	InSealChain         []string       `json:"inSealChain,omitempty"`
	InSealGoType        string         `json:"-"`
	InnerInputName      string         `json:"innerInputName,omitempty"`
	InSealCodecs        []string       `json:"inSealCodecs,omitempty"`
	OutSealChain        []string       `json:"outSealChain,omitempty"`
	OutSealGoType       string         `json:"-"`
	OutPayloadDSL       string         `json:"outPayloadDSL,omitempty"`
	OutSealCodecs       []string       `json:"outSealCodecs,omitempty"`
	InEnvelopeModel     *ModelInfo     `json:"-"`
	OutEnvelopeModel    *ModelInfo     `json:"-"`
	IsReturnSealed      bool           `json:"isReturnSealed"`
	CustomValidate      bool           `json:"-"`
	ValidationCode      string         `json:"-"`
}

type ArgumentInfo struct {
	Name           string     `json:"name"`
	Alias          string     `json:"alias,omitempty"`
	Doc            string     `json:"doc,omitempty"`
	Type           string     `json:"type"`
	GoType         string     `json:"-"`
	Tag            string     `json:"-"`
	IsScalar       bool       `json:"isScalar"`
	IsEnum         bool       `json:"isEnum"`
	ScalarModel    string     `json:"-"`
	BaseGoType     string     `json:"-"`
	GoName         string     `json:"-"`
	Source         string     `json:"source"`
	Validators     []MetaInfo `json:"validators,omitempty"`
	ItemValidators []MetaInfo `json:"itemValidators,omitempty"`
	RefModel       *ModelInfo `json:"-"`
}

// BoundModelFields returns the fields bound outside the request body for a model input.
func (m MethodInfo) BoundModelFields() []ModelField {
	if m.IsArgsWrapped || len(m.Args) != 1 || m.Args[0].RefModel == nil {
		return nil
	}
	var fields, queryDefaults []ModelField
	for _, field := range m.Args[0].RefModel.Fields {
		switch field.Source {
		case "Path", "Header", "Query":
			fields = append(fields, field)
		case "Body":
			if m.Method == "GET" {
				field.Source = "Query"
				queryDefaults = append(queryDefaults, field)
			}
		}
	}
	return append(fields, queryDefaults...)
}

type MetaInfo struct {
	Name          string       `json:"name"`
	Doc           string       `json:"doc,omitempty"`
	Stage         string       `json:"stage,omitempty"` // request, invoke, response
	Scope         string       `json:"scope,omitempty"` // global, specialized
	IsSpecialized bool         `json:"isSpecialized,omitempty"`
	MethodName    string       `json:"methodName,omitempty"` // 仅用于特化调用
	InputType     string       `json:"inputType,omitempty"`  // 仅用于特化调用
	ReturnType    string       `json:"returnType,omitempty"` // 仅用于特化调用
	Args          []ModelField `json:"args,omitempty"`
}

type RenderFuncInfo struct {
	Name     string `json:"-"` // e.g. "Json", "Text"
	MimeType string `json:"-"` // e.g. "application/json"
}

type PermDefine struct {
	Module string
	Perm   string
	Title  string
	Doc    string `json:"-"`
}

type DataContext struct {
	Version                     string                 `json:"version"`
	Package                     string                 `json:"package"`
	Info                        ApiInfo                `json:"info"` // OpenAPI info
	Validators                  []MetaInfo             `json:"validators,omitempty"`
	Decorators                  []MetaInfo             `json:"-"`
	Modules                     []ModuleInfo           `json:"modules"`
	Models                      []*ModelInfo           `json:"models"`
	ModelMap                    map[string]*ModelInfo  `json:"-"`
	Scalars                     map[string]*ScalarInfo `json:"scalars,omitempty"`
	Enums                       map[string]*EnumInfo   `json:"-"`
	OrderedEnums                []*EnumInfo            `json:"enums"`
	GlobalEnums                 []*EnumInfo            `json:"-"`
	GlobalModels                []*ModelInfo           `json:"-"`
	Unions                      []*UnionInfo           `json:"unions,omitempty"`
	UnionMap                    map[string]*UnionInfo  `json:"-"`
	Config                      *config.Config         `json:"-"`
	BodySources                 []BodySourceInfo       `json:"-"`
	ExtraImports                []string               `json:"-"`
	RenderFuncs                 []RenderFuncInfo       `json:"-"` // 收集用到的所有渲染函数
	ModuleSpecializedDecorators map[string][]MetaInfo  `json:"-"` // 按模块收集特化装饰器
	SystemPerms                 []PermDefine           `json:"-"` // 全系统注册的权限标识字典
	SealModels                  []*ModelInfo           `json:"-"` // 系统中用到的 Seal 外壳模型列表
}

type ApiInfo struct {
	Title       string `json:"title"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	BaseURL     string `json:"baseUrl,omitempty"`
}

type BodySourceInfo struct {
	Name  string `json:"name"`
	Alias string `json:"alias"`
}

type ModuleRenderContext struct {
	Version      string
	Package      string
	Config       *config.Config
	Module       ModuleInfo
	ExtraImports []string
}

func generateTags(fieldName string, conf *config.Config, customAlias string) string {
	return generateModelFieldTags(fieldName, conf, nil, customAlias)
}

func generateModelFieldTags(fieldName string, conf *config.Config, allowedTags map[string]bool, customAlias string) string {
	var tags []string
	seenTags := make(map[string]bool)

	// 1. 新版：从 ContentTypes 按需生成 Tag
	if len(conf.Generator.ContentTypes) > 0 {
		priorityKeys := []string{"json", "form", "xml", "yaml", "toml", "msgpack"}

		// 若未指定 allowedTags，默认只保留 default_content_type (通常为 json)
		var activeKeys []string
		if allowedTags != nil && len(allowedTags) > 0 {
			for _, pk := range priorityKeys {
				if allowedTags[pk] {
					activeKeys = append(activeKeys, pk)
				}
			}
			for k := range allowedTags {
				found := false
				for _, pk := range priorityKeys {
					if pk == k {
						found = true
						break
					}
				}
				if !found {
					activeKeys = append(activeKeys, k)
				}
			}
		} else {
			defaultCT := conf.Generator.DefaultContentType
			if defaultCT == "" {
				defaultCT = "json"
			}
			activeKeys = []string{defaultCT}
		}

		for _, k := range activeKeys {
			spec, ok := conf.Generator.ContentTypes[k]
			if !ok || spec.Tag == "" {
				continue
			}
			tagName := spec.Tag
			if seenTags[tagName] {
				continue
			}
			seenTags[tagName] = true

			val := customAlias
			if val == "" {
				caseStyle := spec.Case
				if caseStyle == "" {
					caseStyle = conf.Generator.DefaultCase
				}
				val = formatTagName(fieldName, caseStyle)
			}
			tags = append(tags, fmt.Sprintf("%s:%q", tagName, val))
		}
	}

	if len(tags) == 0 {
		return ""
	}
	return "`" + strings.Join(tags, " ") + "`"
}

func monomorphizeAST(schema *parser.Schema, defaultWrap string) {
	// 1. 构建 ModelDecl 的 Map，用于查找模板定义
	modelDeclMap := make(map[string]*parser.ModelDecl)
	for _, decl := range schema.Declarations {
		if decl.Model != nil {
			modelDeclMap[decl.Model.Name] = decl.Model
		}
	}

	generated := make(map[string]bool)

	var monomorphizeTypeRef func(t *parser.TypeRef, isTopLevelReturnType bool, modName string, activeWrap string)
	monomorphizeTypeRef = func(t *parser.TypeRef, isTopLevelReturnType bool, modName string, activeWrap string) {
		if t == nil {
			return
		}

		// 深度优先，先递归单态化子泛型实参
		for i := range t.TypeArgs {
			monomorphizeTypeRef(&t.TypeArgs[i], false, modName, activeWrap)
		}

		// 判定当前类型是否是最外层被剥离的 wrapper
		isUnwrappedWrapper := false
		if isTopLevelReturnType {
			if activeWrap != "" && strings.ToLower(activeWrap) != "none" {
				if t.Name == activeWrap {
					isUnwrappedWrapper = true
				}
			} else if activeWrap == "" {
				if model, ok := modelDeclMap[t.Name]; ok && model.Keyword == "wrap" {
					isUnwrappedWrapper = true
				}
			}
		}

		if len(t.TypeArgs) > 0 && !isUnwrappedWrapper {
			origModel, ok := modelDeclMap[t.Name]
			if !ok {
				return
			}

			// 生成单态化名称，例如 ListResRoleInfo；如果泛型实参是切片，则增加 List 前缀，如 ListResListRoleInfo
			monoName := t.Name
			for _, arg := range t.TypeArgs {
				argName := capitalize(arg.Name)
				for i := 0; i < arg.GetArrayDepth(); i++ {
					argName = "List" + argName
				}
				monoName += argName
			}

			if !generated[monoName] {
				generated[monoName] = true

				newModel := &parser.ModelDecl{
					Pos:        origModel.Pos,
					Doc:        origModel.Doc + fmt.Sprintf(" (单态化展开自 %s)", formatTypeRef(*t)),
					Directives: origModel.Directives,
					Keyword:    "type", // 单态化后均转为普通 type 结构体
					Name:       monoName,
					TypeParams: nil,
				}

				// 映射泛型参数
				paramMap := make(map[string]parser.TypeRef)
				for idx, paramName := range origModel.TypeParams {
					if idx < len(t.TypeArgs) {
						paramMap[paramName] = t.TypeArgs[idx]
					}
				}

				// 拷贝并替换属性的泛型类型
				for _, prop := range origModel.Properties {
					newProp := prop

					var replaceType func(tr *parser.TypeRef)
					replaceType = func(tr *parser.TypeRef) {
						if tr == nil {
							return
						}
						if argRef, isGeneric := paramMap[tr.Name]; isGeneric {
							tr.Name = argRef.Name
							tr.TypeArgs = argRef.TypeArgs

							currentDepth := tr.GetArrayDepth()
							argDepth := argRef.GetArrayDepth()
							totalDepth := currentDepth + argDepth
							if totalDepth > 0 {
								tr.IsArray = true
								tr.ArrayDepth = totalDepth
							}
							if argRef.ItemNotNull {
								tr.ItemNotNull = true
							}
							if argRef.ArrNotNull || (currentDepth > 0 && tr.ArrNotNull) {
								tr.ArrNotNull = true
							}
						}
						for i := range tr.TypeArgs {
							replaceType(&tr.TypeArgs[i])
						}
					}

					replaceType(&newProp.Type)

					// 递归单态化属性类型（例如 rows: TreeNode<T> 展开为 rows: TreeNodeRoleInfo）
					monomorphizeTypeRef(&newProp.Type, false, modName, activeWrap)

					newModel.Properties = append(newModel.Properties, newProp)
				}

				// 注入到 schema 声明中，跟随当前的 module
				if modName != "" {
					schema.Declarations = append(schema.Declarations, parser.Declaration{
						Module: &parser.ModuleDecl{
							Name: modName,
						},
					})
				}
				schema.Declarations = append(schema.Declarations, parser.Declaration{
					Pos:   newModel.Pos,
					Model: newModel,
				})
				modelDeclMap[monoName] = newModel
			}

			// 将当前 TypeRef 修改为指向单态化后的新类型
			t.Name = monoName
			t.TypeArgs = nil
		}
	}

	// 遍历原有的所有声明，处理其中的类型引用
	numDecls := len(schema.Declarations)
	currentModule := ""
	for i := 0; i < numDecls; i++ {
		decl := &schema.Declarations[i]
		if decl.Module != nil {
			currentModule = decl.Module.Name
		}

		if decl.Model != nil {
			// 对 Model 的属性字段进行单态化扫描
			for j := range decl.Model.Properties {
				monomorphizeTypeRef(&decl.Model.Properties[j].Type, false, currentModule, "")
			}
		}

		if decl.Group != nil {
			groupWrap := defaultWrap
			if v, ok := metaGet(decl.Group.Meta, "wrap"); ok {
				groupWrap = v
			}
			// 对 API 端点进行单态化扫描
			for j := range decl.Group.Endpoints {
				ep := &decl.Group.Endpoints[j]
				epWrap := groupWrap
				if v, ok := metaGet(ep.ResponseMeta, "wrap"); ok {
					epWrap = v
				}
				if ep.ReturnType != nil {
					monomorphizeTypeRef(ep.ReturnType, true, currentModule, epWrap)
				}
				for k := range ep.Args {
					monomorphizeTypeRef(&ep.Args[k].Type, false, currentModule, "")
				}
			}
		}
	}
}

func Generate(schema *parser.Schema, targetDir string, conf *config.Config) error {
	// 动态合并配置中的自定义缩略词白名单（保留用户传入的原样大小写，如 GIDs）
	if conf != nil && conf.Generator.GoInitialisms != nil {
		initialismsMu.Lock()
		for _, init := range conf.Generator.GoInitialisms {
			trimmed := strings.TrimSpace(init)
			if trimmed == "" {
				continue
			}
			upper := strings.ToUpper(trimmed)
			commonInitialisms[upper] = true
			customInitialisms[upper] = trimmed
		}
		initialismsMu.Unlock()
	}

	defaultWrap := "ResData"
	if conf.Generator.DefaultWrap != "" {
		defaultWrap = conf.Generator.DefaultWrap
	}
	monomorphizeAST(schema, defaultWrap)

	ctx := &DataContext{
		Version:  Version,
		Package:  "resolver",
		ModelMap: make(map[string]*ModelInfo),
		Scalars:  make(map[string]*ScalarInfo),
		UnionMap: make(map[string]*UnionInfo),
		Config:   conf,
		Info: ApiInfo{
			Title:   "Resgen Generated API",
			Version: "1.0.0",
			BaseURL: conf.Generator.BaseURL,
		},
		ModuleSpecializedDecorators: make(map[string][]MetaInfo),
	}

	if conf.Generator.Package != "" {
		ctx.Package = conf.Generator.Package
	}

	var sourceKeys []string
	for alias := range conf.Generator.ContentTypes {
		sourceKeys = append(sourceKeys, alias)
	}
	sort.Strings(sourceKeys)
	for _, alias := range sourceKeys {
		ctx.BodySources = append(ctx.BodySources, BodySourceInfo{
			Name:  capitalize(alias),
			Alias: alias,
		})
	}

	// 始终注册默认 Content-Type 对应的 Render 函数
	defaultMime := resolveMimeType(conf.Generator.DefaultContentType, conf)
	addRenderFunc(ctx, defaultMime)
	// 也始终注册 JSON（因为错误响应通常是 JSON）
	addRenderFunc(ctx, "application/json")

	validatorMap := make(map[string]MetaInfo)

	decoratorMap := make(map[string]MetaInfo)

	requiredInfo := MetaInfo{Name: "Required"}
	validatorMap["required"] = requiredInfo
	ctx.Validators = append(ctx.Validators, requiredInfo)

	var currentModule string
	var currentFile string
	for _, decl := range schema.Declarations {
		if decl.Pos.Filename != "" && decl.Pos.Filename != currentFile {
			currentFile = decl.Pos.Filename
			currentModule = "" // 切换新文件时重置模块，未显式声明 module 的文件一律视为无模块公共声明
		}
		if decl.Module != nil {
			currentModule = decl.Module.Name
			if decl.Module.Doc != "" {
				ctx.Info.Description = decl.Module.Doc
			}
		}
		if decl.Decorator != nil {
			info := MetaInfo{
				Name: capitalize(decl.Decorator.Name),
				Doc:  decl.Decorator.Doc,
			}
			if stage, ok := metaGet(decl.Decorator.Meta, "stage"); ok {
				info.Stage = strings.ToLower(stage)
			} else {
				info.Stage = "request" // 默认阶段
			}

			if scope, ok := metaGet(decl.Decorator.Meta, "scope"); ok {
				info.Scope = strings.ToLower(scope)
			} else {
				// 默认作用域逻辑：invoke/response 默认为 specialized, request 默认为 global
				if info.Stage == "request" {
					info.Scope = "global"
				} else {
					info.Scope = "specialized"
				}
			}
			if info.Scope == "specialized" {
				info.IsSpecialized = true
			}
			for _, arg := range decl.Decorator.Args {
				// 强制使用非指针类型作为装饰器/验证器的参数
				argType := arg.Type
				argType.ItemNotNull = true
				goType := ToGoType(argType, ctx.Config, &ctx.ExtraImports, "", ctx.ModelMap)
				info.Args = append(info.Args, ModelField{
					Name:   capitalize(arg.Name),
					Type:   goType,
					GoType: goType,
				})
			}
			if decl.Decorator.IsDec {
				if !info.IsSpecialized {
					ctx.Decorators = append(ctx.Decorators, info)
				}
				decoratorMap[strings.ToLower(decl.Decorator.Name)] = info
			} else {
				if strings.ToLower(decl.Decorator.Name) != "required" {
					ctx.Validators = append(ctx.Validators, info)
					validatorMap[strings.ToLower(decl.Decorator.Name)] = info
				}
			}
		}
		if decl.Scalar != nil {
			rawType := decl.Scalar.Name
			var mapping *config.ScalarConfig
			if conf != nil && conf.Scalars != nil {
				if m, ok := conf.Scalars[decl.Scalar.Name]; ok && m.Model != "" {
					mapping = &m
					rawType = m.Model
				}
			}
			resolvedGoType, importPath := parseCustomType(rawType)
			if importPath != "" {
				addImport(&ctx.ExtraImports, importPath)
			}

			baseType := "string"
			if decl.Scalar.Base != "" {
				baseType = decl.Scalar.Base
			}

			if baseType == "File" {
				return fmt.Errorf("语义错误：自定义标量 '%s' 不能继承自 File 类型。File 是专用于文件上传的内置数据流类型，无法作为标量基础类型使用", decl.Scalar.Name)
			}

			// 🌟 奇迹时刻：自动进行 AST 物理分析、契约验证与 Target 类型智能推导！
			if mapping != nil {
				res, err := AnalyzeScalar(mapping.Model, baseType, conf.Generator.ScalarStyle)
				if err != nil {
					// ❌ 静态语义强校验报错！直接返回，优雅终止代码生成
					return fmt.Errorf("自定义标量 '%s' 物理类型校验失败！\n%v", decl.Scalar.Name, err)
				}
				if res != nil {
					// 智能写回物理目标类型
					if res.TargetType != "" {
						mapping.Target = res.TargetType
						// 动态更新 conf 中的 Scalars 映射，以让后面的 ToGoType 直接取得推导出的 target
						conf.Scalars[decl.Scalar.Name] = *mapping
					}
					// 智能自动导入目标类型的物理包
					if res.ImportPath != "" {
						addImport(&ctx.ExtraImports, res.ImportPath)
					}
				}
			}

			ctx.Scalars[decl.Scalar.Name] = &ScalarInfo{
				Name:     decl.Scalar.Name,
				Doc:      decl.Scalar.Doc,
				BaseType: baseType,
				GoType:   resolvedGoType,
			}
		}
		if decl.Union != nil {
			u := &UnionInfo{
				Name:      decl.Union.Name,
				Doc:       decl.Union.Doc,
				ParamName: decl.Union.ParamName,
			}
			for _, c := range decl.Union.Cases {
				if c.Type == "File" {
					return fmt.Errorf("语义错误：联合类型 '%s' 的分支 '%s' 不能使用 File 类型。文件流无法在多态 JSON 中进行序列化与反序列化", decl.Union.Name, c.Key)
				}
				goType := c.Type
				if c.Type != "Any" {
					goType = ToGoType(parser.TypeRef{Name: c.Type}, ctx.Config, &ctx.ExtraImports, "", ctx.ModelMap)
				} else {
					goType = "any"
				}
				u.Cases = append(u.Cases, UnionCaseInfo{
					IsDefault: c.IsDefault,
					Key:       c.Key,
					Type:      c.Type,
					GoType:    goType,
				})
			}
			ctx.Unions = append(ctx.Unions, u)
			ctx.UnionMap[u.Name] = u
		}
		if decl.Enum != nil {
			srcFile := filepath.Base(decl.Enum.Pos.Filename)
			if srcFile == "." || srcFile == "/" || srcFile == "\\" {
				srcFile = filepath.Base(decl.Pos.Filename)
			}
			e := &EnumInfo{
				Name:       decl.Enum.Name,
				Doc:        decl.Enum.Doc,
				Module:     currentModule,
				SourceFile: srcFile,
				BaseType:   "String", // Default
			}
			if decl.Enum.BaseType != "" {
				e.BaseType = decl.Enum.BaseType
			}

			// Determine Go physical type from BaseType
			physicalBaseType := e.BaseType
			if s, ok := ctx.Scalars[e.BaseType]; ok {
				physicalBaseType = s.BaseType
			}
			e.BaseGoType = toGoPhysicalBaseType(physicalBaseType)

			for _, c := range decl.Enum.Cases {
				val := ""
				isString := false
				if c.Value.String != nil {
					val = *c.Value.String
					isString = true
				} else if c.Value.Int != nil {
					val = fmt.Sprintf("%d", *c.Value.Int)
				} else if c.Value.Float != nil {
					val = fmt.Sprintf("%f", *c.Value.Float)
				}

				e.Cases = append(e.Cases, EnumCaseInfo{
					Name:     c.Name,
					Doc:      resolveComment(c.Doc, c.TrailingDoc),
					Value:    val,
					IsString: isString,
				})
			}
			if ctx.Enums == nil {
				ctx.Enums = make(map[string]*EnumInfo)
			}
			ctx.Enums[e.Name] = e
			ctx.OrderedEnums = append(ctx.OrderedEnums, e)
		}
		if decl.Model != nil {
			mName := currentModule
			if mName == "" {
				mName = "Default"
			}
			isWrapper := decl.Model.Keyword == "wrap"
			if !isWrapper {
				for _, d := range decl.Model.Directives {
					if strings.ToLower(d.Name) == "wrapper" {
						isWrapper = true
						break
					}
				}
			}
			srcFile := filepath.Base(decl.Model.Pos.Filename)
			if srcFile == "." || srcFile == "/" || srcFile == "\\" {
				srcFile = filepath.Base(decl.Pos.Filename)
			}
			m := &ModelInfo{
				Name:       decl.Model.Name,
				IsInput:    decl.Model.Keyword == "input",
				IsWrapper:  isWrapper,
				Module:     mName,
				SourceFile: srcFile,
				Doc:        decl.Model.Doc,
				TypeParams: decl.Model.TypeParams,
			}
			ctx.Models = append(ctx.Models, m)
			ctx.ModelMap[decl.Model.Name] = m
		}
	}

	for _, decl := range schema.Declarations {
		if decl.Model != nil {
			m := ctx.ModelMap[decl.Model.Name]
			for _, field := range decl.Model.Properties {
				if field.Type.Name == "Field" {
					return fmt.Errorf("语义错误：模型属性 '%s.%s' 不能使用 'Field' 类型。'Field' 是专属于校验器形参的字段引用元类型，绝对不能作为普通属性类型！若需表达动态或任意结构数据，请选用 'Any' 类型", decl.Model.Name, field.Name)
				}
				if !m.IsInput && field.Type.Name == "File" {
					return fmt.Errorf("语义错误：输出模型 '%s.%s' 不能包含 'File' 属性字段。文件流无法在 JSON/XML 结构体内部嵌套序列化返回；若接口需返回/下载文件，请将接口的返回值直接声明为 'File' (例如 => Download(): File [ctype=stream])", decl.Model.Name, field.Name)
				}
				fieldType := ToGoType(field.Type, ctx.Config, &ctx.ExtraImports, m.Name+"."+field.Name, ctx.ModelMap)
				goType := fieldType
				if m.IsWrapper {
					for _, tp := range m.TypeParams {
						if field.Type.Name == tp {
							goType = "any"
							if field.Type.GetArrayDepth() > 0 {
								goType = strings.Repeat("[]", field.Type.GetArrayDepth()) + "any"
							}
							break
						}
					}
				}
				if ctx.UnionMap[field.Type.Name] != nil {
					goType = "any"
					if field.Type.GetArrayDepth() > 0 {
						goType = strings.Repeat("[]", field.Type.GetArrayDepth()) + "any"
					}
				}
				alias := extractAliasDirective(field.Directives)
				jsonName := field.Name
				if alias != "" {
					jsonName = alias
				}
				m.Fields = append(m.Fields, ModelField{
					Name:     capitalize(field.Name),
					JSONName: jsonName,
					Alias:    alias,
					Doc:      resolveComment(field.Doc, field.TrailingDoc),
					Type:     fieldType,
					GoType:   goType,
					IsScalar: ctx.Scalars[field.Type.Name] != nil,
					IsEnum:   ctx.Enums[field.Type.Name] != nil,
					ScalarModel: func() string {
						if s, ok := ctx.Config.Scalars[field.Type.Name]; ok && s.Model != "" {
							base, _ := parseCustomType(s.Model)
							return base
						}
						return field.Type.Name
					}(),
					BaseGoType: func() string {
						if s := ctx.Scalars[field.Type.Name]; s != nil {
							return toGoPhysicalBaseType(s.BaseType)
						} else {
							return goType
						}
					}(),
					OriginalType: formatTypeRef(field.Type),
					Tag:          generateTags(field.Name, ctx.Config, alias),
					XMLName: func() string {
						if alias != "" {
							return alias
						}
						caseStyle := ""
						if spec, ok := ctx.Config.Generator.ContentTypes["xml"]; ok && spec.Case != "" {
							caseStyle = spec.Case
						} else {
							caseStyle = ctx.Config.Generator.DefaultCase
						}
						return formatTagName(field.Name, caseStyle)
					}(),
					Source:           "Body", // Default to Body
					RefModel:         ctx.ModelMap[field.Type.Name],
					IsUnion:          ctx.UnionMap[field.Type.Name] != nil,
					UnionModel:       ctx.UnionMap[field.Type.Name],
					UnionParamExp:    strings.Trim(field.Type.UnionParam, "()"),
					UnionParamGoName: capitalize(strings.TrimPrefix(strings.Trim(field.Type.UnionParam, "()"), "input.")),
				})
				if ctx.Scalars[field.Type.Name] != nil {
					m.HasScalar = true
				}
				if ctx.UnionMap[field.Type.Name] != nil {
					m.HasUnion = true
				}
			}
		}
	}

	// 剔除仅仅在注解（如 @payload(T)）中使用、而在 Go 结构体字段中未被真实作为 Go 类型的 TypeParams
	for _, m := range ctx.Models {
		if len(m.TypeParams) > 0 {
			var realParams []string
			for _, tp := range m.TypeParams {
				used := false
				for _, f := range m.Fields {
					if f.Type == tp || strings.HasPrefix(f.Type, tp) || strings.HasSuffix(f.Type, tp) || strings.Contains(f.Type, tp) {
						used = true
						break
					}
				}
				if used {
					realParams = append(realParams, tp)
				}
			}
			m.TypeParams = realParams
		}
	}

	// 强制校验：所有联合类型（Union）的判别器必须且只能是枚举类型（Enum）
	for _, u := range ctx.Unions {
		if ctx.Enums[u.ParamName] == nil {
			return fmt.Errorf("语义错误：联合类型 '%s' 的判别器 '%s' 无效。判别器被极其严格地限制为必须且只能是一个枚举 (Enum) 类型，请检查是否拼写错误或错误使用了其他类型", u.Name, u.ParamName)
		}
	}

	// 冒泡传递 HasScalar 和 HasUnion 属性（解决多级嵌套结构体的传递）
	changed := true
	for changed {
		changed = false
		for _, m := range ctx.Models {
			for _, f := range m.Fields {
				if f.RefModel != nil {
					if !m.HasScalar && f.RefModel.HasScalar {
						m.HasScalar = true
						changed = true
					}
					if !m.HasUnion && f.RefModel.HasUnion {
						m.HasUnion = true
						changed = true
					}
				}
			}
		}
	}

	// 计算每个字段的 GoTypeDTO、IsArray、IsPointer 辅助属性
	for _, m := range ctx.Models {
		populateModelFieldMeta(m)
	}

	// 验证所有联合类型的声明是否合法 (判别器类型必须是枚举)
	for _, u := range ctx.Unions {
		if ctx.Enums[u.ParamName] == nil {
			return fmt.Errorf("联合类型 %s 声明的判别器类型 %s 不合法，必须为枚举类型", u.Name, u.ParamName)
		}
	}

	// 多态 Union 约束验证
	for _, m := range ctx.Models {
		if !m.HasUnion {
			continue
		}
		for _, f := range m.Fields {
			if f.IsUnion {
				found := false
				for _, pf := range m.Fields {
					if pf.Name == f.UnionParamGoName {
						cleanDiscType := strings.Trim(pf.OriginalType, "*! ")
						// 判别器类型必须是枚举
						if ctx.Enums[cleanDiscType] == nil {
							return fmt.Errorf("模型 %s 的多态联合类型字段 %s 依赖的判别器字段 %s 必须为枚举类型 (当前为 %s)", m.Name, f.Name, f.UnionParamGoName, pf.OriginalType)
						}

						// 强类型比对：判别器字段的类型必须与联合类型定义时要求的类型一致
						if !strings.EqualFold(cleanDiscType, f.UnionModel.ParamName) {
							return fmt.Errorf("模型 %s 的多态联合类型字段 %s 依赖的判别器字段 %s 类型不匹配：期望 %s，实际为 %s", m.Name, f.Name, f.UnionParamGoName, f.UnionModel.ParamName, pf.OriginalType)
						}

						found = true
						break
					}
				}
				if !found {
					return fmt.Errorf("模型 %s 的多态联合类型字段 %s 依赖的判别器字段 %s 未在模型中定义", m.Name, f.Name, f.UnionParamGoName)
				}
			}
		}
	}

	for _, decl := range schema.Declarations {
		if decl.Model != nil {
			m := ctx.ModelMap[decl.Model.Name]
			for i, field := range decl.Model.Properties {
				isArr := field.Type.GetArrayDepth() > 0
				if (!isArr && field.Type.ItemNotNull) || (isArr && field.Type.ArrNotNull) {
					m.Fields[i].Validators = append(m.Fields[i].Validators, requiredInfo)
				}
				if isArr && field.Type.ItemNotNull {
					m.Fields[i].ItemValidators = append(m.Fields[i].ItemValidators, requiredInfo)
				}
				for _, d := range field.Directives {
					switch strings.ToLower(d.Name) {
					case "path", "query", "header":
						m.Fields[i].Source = capitalize(d.Name)
						continue
					case "alias":
						continue
					case "required":
						hasReq := false
						for _, v := range m.Fields[i].Validators {
							if strings.EqualFold(v.Name, "required") {
								hasReq = true
								break
							}
						}
						if !hasReq {
							m.Fields[i].Validators = append(m.Fields[i].Validators, requiredInfo)
						}
						continue
					case "payload":
						m.Fields[i].IsPayload = true
						if len(d.Args) > 0 {
							if d.Args[0].Value.Ident != nil {
								m.Fields[i].PayloadArg = *d.Args[0].Value.Ident
							} else if d.Args[0].Value.String != nil {
								m.Fields[i].PayloadArg = *d.Args[0].Value.String
							}
						}
						if len(d.Args) > 1 {
							if d.Args[1].Value.Ident != nil {
								m.Fields[i].PayloadCodec = *d.Args[1].Value.Ident
							} else if d.Args[1].Value.String != nil {
								m.Fields[i].PayloadCodec = *d.Args[1].Value.String
							}
						}
						continue
					}
					vInfo, _ := validatorMap[strings.ToLower(d.Name)]
					m.Fields[i].Validators = append(m.Fields[i].Validators, MetaInfo{
						Name: capitalize(d.Name),
						Doc:  vInfo.Doc,
						Args: extractAndPadArgs(d.Name, d.Args, validatorMap, &ctx.Validators, m, "input.", ctx.ModelMap),
					})
				}
			}
		}
	}

	currentModule = ""
	for _, decl := range schema.Declarations {
		if decl.Module != nil {
			currentModule = decl.Module.Name
		}
		if decl.Group != nil {
			modName := currentModule
			if modName == "" {
				modName = "Default"
			}

			gName := decl.Group.Name
			if gName == "" {
				gName = strings.TrimPrefix(decl.Group.Path, "/")
				if gName == "" {
					gName = "Root"
				}
			}
			group := GroupInfo{
				Path: decl.Group.Path,
				Name: capitalize(gName),
				Doc:  decl.Group.Doc,
			}
			groupErrorType := ctx.Config.Generator.DefaultWrap
			groupSuccessStatus := ctx.Config.Generator.DefaultOkStatus
			// 从组级 Meta 中读取 wrap 设置
			if v, ok := metaGet(decl.Group.Meta, "wrap"); ok {
				groupErrorType = v
			}
			if v, ok := metaGetInt(decl.Group.Meta, "state"); ok {
				groupSuccessStatus = v
			}
			// 组级普通装饰器
			for _, d := range decl.Group.Directives {
				dInfo, _ := decoratorMap[strings.ToLower(d.Name)]
				meta := MetaInfo{
					Name:  capitalize(d.Name),
					Doc:   dInfo.Doc,
					Stage: dInfo.Stage,
					Args:  extractAndPadArgs(d.Name, d.Args, decoratorMap, &ctx.Decorators, nil, "", ctx.ModelMap),
				}
				switch dInfo.Stage {
				case "invoke":
					group.InvokeDecorators = append(group.InvokeDecorators, meta)
				case "response":
					group.ResponseDecorators = append(group.ResponseDecorators, meta)
				default:
					group.RequestDecorators = append(group.RequestDecorators, meta)
				}
			}
			for _, ep := range decl.Group.Endpoints {
				// 从接口级 ResponseMeta 读取 wrap/state；接口优先于组级
				errorType := groupErrorType
				successStatus := groupSuccessStatus
				if v, ok := metaGet(ep.ResponseMeta, "wrap"); ok {
					errorType = v
				}
				if v, ok := metaGetInt(ep.ResponseMeta, "state"); ok {
					successStatus = v
				}

				isErrorWrapped := false
				errorTypeBase := ""
				if baseModel, ok := ctx.ModelMap[errorType]; ok && baseModel.IsWrapper {
					isErrorWrapped = true
					errorTypeBase = baseModel.Name
				}

				isNoWrap := false
				if strings.ToLower(errorType) == "none" {
					isNoWrap = true
				}

				var fullReturnType string
				var innerReturnType string
				isReturnWrapped := false
				returnTypeBase := ""
				isReturnArray := false
				if ep.ReturnType != nil {
					var checkFileArray func(t parser.TypeRef) bool
					checkFileArray = func(t parser.TypeRef) bool {
						if t.Name == "File" && t.IsArray {
							return true
						}
						for _, arg := range t.TypeArgs {
							if checkFileArray(arg) {
								return true
							}
						}
						return false
					}
					if checkFileArray(*ep.ReturnType) {
						return fmt.Errorf("语义错误：接口 [%s %s] 的出参不能声明为文件数组 '[File]'。单个 HTTP 响应无法承载多个独立文件流。推荐方案：1) 打包为 ZIP 压缩流返回 (返回类型设为 File [ctype=zip])；2) 或返回包含下载地址的文件列表结构 (例如 ResData<[FileItem]>)。", ep.Method, ep.Path)
					}

					// 响应 MIME 类型：优先接口 ResponseMeta[ctype]，无则 fallback 到 default_content_type
					var responseContentType string
					if v, ok := metaGet(ep.ResponseMeta, "ctype"); ok {
						responseContentType = v
					} else {
						responseContentType = ctx.Config.Generator.DefaultContentType
					}
					responseMimeType := resolveMimeType(responseContentType, ctx.Config)

					isStreamResp := false
					if ep.ReturnType != nil && ep.ReturnType.Name == "File" {
						isStreamResp = true
					}
					if isStreamMime(responseMimeType) {
						isStreamResp = true
					}

					isDynamicStream := false
					if isStreamResp {
						rawCType := strings.ToLower(responseContentType)
						if rawCType == "stream" || rawCType == "bin" || rawCType == "octet-stream" || responseMimeType == "application/octet-stream" {
							isDynamicStream = true
						}
					}

					contextStr := ep.Name + ".Return"
					if isDynamicStream {
						contextStr = ep.Name + ".DynamicReturn"
					}

					fullReturnType = ToGoType(*ep.ReturnType, ctx.Config, &ctx.ExtraImports, contextStr, ctx.ModelMap)
					innerReturnType = fullReturnType
					if baseModel, ok := ctx.ModelMap[ep.ReturnType.Name]; ok && baseModel.IsWrapper {
						// 判定 ep.ReturnType 是否作为当前接口的“最外层响应外壳”进行 Unwrap：
						// 1. 若当前接口配置/继承了有效的顶层包装器 (isErrorWrapped == true，例如 errorType == "ResData")：
						//    - 只有当出参顶层类型名与当前生效的外层包装器一致 (ep.ReturnType.Name == errorType) 时，才视作显式声明的外壳并执行 Unwrap；
						//    - 若出参顶层类型名与 errorType 不同 (例如 ep.ReturnType.Name == "ListRes")，则说明它是装载在 ResData.data 内部的业务数据模型，不应作为外层壳解包。
						// 2. 若当前接口无顶层包装器或显式禁用了外层包装器 (isNoWrap == true 或 !isErrorWrapped)：
						//    - 出参本身的 wrapper 即为顶层响应外壳，执行 Unwrap。
						shouldUnwrap := false
						if isErrorWrapped {
							if ep.ReturnType.Name == errorType {
								shouldUnwrap = true
							}
						} else {
							shouldUnwrap = true
						}

						if shouldUnwrap {
							isReturnWrapped = true
							returnTypeBase = baseModel.Name
							if len(ep.ReturnType.TypeArgs) > 0 {
								innerReturnType = ToGoType(ep.ReturnType.TypeArgs[0], ctx.Config, &ctx.ExtraImports, ep.Name+".InnerReturn", ctx.ModelMap)
								isReturnArray = ep.ReturnType.TypeArgs[0].GetArrayDepth() > 0
							}
						} else {
							isReturnArray = ep.ReturnType.GetArrayDepth() > 0
						}
					} else {
						isReturnArray = ep.ReturnType.GetArrayDepth() > 0
					}
				}

				// 接口级装饰器（组级已统一继承，接口级同名装饰器覆盖组级）
				var filteredDirectives []parser.DirectiveUsage
				epDirectivesConsumed := make([]bool, len(ep.Directives))
				for _, gd := range decl.Group.Directives {
					overridden := false
					for idx, ed := range ep.Directives {
						if strings.EqualFold(gd.Name, ed.Name) {
							filteredDirectives = append(filteredDirectives, ed)
							epDirectivesConsumed[idx] = true
							overridden = true
							break
						}
					}
					if !overridden {
						filteredDirectives = append(filteredDirectives, gd)
					}
				}
				for idx, ed := range ep.Directives {
					if !epDirectivesConsumed[idx] {
						filteredDirectives = append(filteredDirectives, ed)
					}
				}

				isSuccessNoWrap := false
				if ep.ReturnType != nil && ep.ReturnType.Name == "File" {
					isSuccessNoWrap = true
				}
				if v, ok := metaGet(ep.ResponseMeta, "ctype"); ok {
					ctypeLower := strings.ToLower(v)
					if ctypeLower == "stream" || ctypeLower == "multipart" || isStreamMime(resolveMimeType(v, ctx.Config)) {
						isSuccessNoWrap = true
					}
				}

				var responseContentType string
				if v, ok := metaGet(ep.ResponseMeta, "ctype"); ok {
					responseContentType = v
				} else {
					responseContentType = ctx.Config.Generator.DefaultContentType
				}
				responseMimeType := resolveMimeType(responseContentType, ctx.Config)

				isStreamResp := false
				if ep.ReturnType != nil && ep.ReturnType.Name == "File" {
					isStreamResp = true
				}
				if isStreamMime(responseMimeType) {
					isStreamResp = true
				}

				isDynamicStream := false
				if isStreamResp {
					rawCType := strings.ToLower(responseContentType)
					if rawCType == "stream" || rawCType == "bin" || rawCType == "octet-stream" || responseMimeType == "application/octet-stream" {
						isDynamicStream = true
					}
				}

				epSrcFile := filepath.Base(ep.Pos.Filename)
				if epSrcFile == "." || epSrcFile == "/" || epSrcFile == "\\" {
					epSrcFile = filepath.Base(decl.Pos.Filename)
				}
				method := MethodInfo{
					Name:       ep.Name,
					Doc:        resolveComment(ep.Doc, ep.TrailingDoc),
					SourceFile: epSrcFile,
					Method:     strings.ToUpper(ep.Method),
					Path:       ep.Path,
					FullPath:   decl.Group.Path + ep.Path,
					ReturnType: fullReturnType,
					ReturnTypeDSL: func() string {
						if ep.ReturnType != nil {
							dsl := formatTypeRef(*ep.ReturnType)
							if !isReturnWrapped && !isSuccessNoWrap && !isNoWrap && errorType != "" && strings.ToLower(errorType) != "none" {
								return errorType + "<" + dsl + ">"
							}
							return dsl
						}
						return ""
					}(),
					InnerReturnType: innerReturnType,
					IsReturnWrapped: isReturnWrapped,
					ReturnTypeBase:  returnTypeBase,
					InnerReturnModel: func() *ModelInfo {
						if ep.ReturnType != nil && isReturnWrapped && len(ep.ReturnType.TypeArgs) > 0 {
							return ctx.ModelMap[ep.ReturnType.TypeArgs[0].Name]
						}
						return nil
					}(),
					ErrorType:           errorType,
					IsErrorWrapped:      isErrorWrapped,
					ErrorTypeBase:       errorTypeBase,
					IsNoWrap:            isNoWrap,
					IsSuccessNoWrap:     isSuccessNoWrap,
					IsDynamicStream:     isDynamicStream,
					IsReturnArray:       isReturnArray,
					SuccessStatus:       successStatus,
					IsArgsWrapped:       true,
					ResponseContentType: responseContentType,
					ResponseMimeType:    responseMimeType,
				}

				if isStreamResp {
					method.ResponseRenderFunc = "Stream"
					hasStreamRF := false
					for _, rf := range ctx.RenderFuncs {
						if rf.Name == "Stream" {
							hasStreamRF = true
							break
						}
					}
					if !hasStreamRF {
						ctx.RenderFuncs = append(ctx.RenderFuncs, RenderFuncInfo{Name: "Stream", MimeType: "application/octet-stream"})
					}
				} else {
					method.ResponseRenderFunc = addRenderFunc(ctx, method.ResponseMimeType)
				}

				// 错误响应 MIME 类型：ResponseMeta[etype]，无则 fallback 到 default_content_type
				if v, ok := metaGet(ep.ResponseMeta, "etype"); ok {
					method.ErrorContentType = v
					method.ErrorMimeType = resolveMimeType(v, ctx.Config)
				} else {
					method.ErrorContentType = ctx.Config.Generator.DefaultContentType
					method.ErrorMimeType = resolveMimeType(ctx.Config.Generator.DefaultContentType, ctx.Config)
				}
				method.ErrorRenderFunc = addRenderFunc(ctx, method.ErrorMimeType)

				var args []ArgumentInfo
				for _, arg := range ep.Args {
					goType := ToGoType(arg.Type, ctx.Config, &ctx.ExtraImports, ep.Name+"."+arg.Name, ctx.ModelMap)
					alias := extractAliasDirective(arg.Directives)
					argName := arg.Name
					if alias != "" {
						argName = alias
					}
					argInfo := ArgumentInfo{
						Name: argName, Alias: alias, GoName: capitalize(arg.Name), Type: formatTypeRef(arg.Type), GoType: goType, Source: "Body", Doc: arg.Doc,
						IsScalar: ctx.Scalars[arg.Type.Name] != nil,
						IsEnum:   ctx.Enums[arg.Type.Name] != nil,
						ScalarModel: func() string {
							if s, ok := ctx.Config.Scalars[arg.Type.Name]; ok && s.Model != "" {
								base, _ := parseCustomType(s.Model)
								return base
							}
							if arg.Type.Name == "Any" {
								return "AnyType"
							}
							if ctx.UnionMap[arg.Type.Name] != nil {
								return "UnionKind"
							}
							if ctx.Enums[arg.Type.Name] != nil {
								return ctx.Enums[arg.Type.Name].Name
							}
							return arg.Type.Name
						}(),
						BaseGoType: func() string {
							if s := ctx.Scalars[arg.Type.Name]; s != nil {
								return toGoPhysicalBaseType(s.BaseType)
							} else {
								return goType
							}
						}(),
					}
					if method.Method == "GET" {
						argInfo.Source = "Query"
						if ref, ok := ctx.ModelMap[arg.Type.Name]; ok {
							for _, f := range ref.Fields {
								cleanFType := strings.Trim(f.OriginalType, "*[]! ")
								if fRef, ok := ctx.ModelMap[cleanFType]; ok && len(fRef.Fields) > 0 {
									return fmt.Errorf("%s: GET 方法 %s 的参数 %s 包含嵌套结构体 %s，GET 参数必须是扁平结构", ep.Pos, ep.Name, arg.Name, f.Name)
								}
							}
						}
					}
					if arg.Type.Name == "File" {
						argInfo.Source = "Form"
					}
					isArr := arg.Type.GetArrayDepth() > 0
					if (!isArr && arg.Type.ItemNotNull) || (isArr && arg.Type.ArrNotNull) {
						argInfo.Validators = append(argInfo.Validators, requiredInfo)
					}
					if isArr && arg.Type.ItemNotNull {
						argInfo.ItemValidators = append(argInfo.ItemValidators, requiredInfo)
					}

					for _, d := range arg.Directives {
						switch strings.ToLower(d.Name) {
						case "path", "query", "header":
							argInfo.Source = capitalize(d.Name)
						case "alias":
							continue
						case "required":
							hasReq := false
							for _, v := range argInfo.Validators {
								if strings.EqualFold(v.Name, "required") {
									hasReq = true
									break
								}
							}
							if !hasReq {
								argInfo.Validators = append(argInfo.Validators, requiredInfo)
							}
							continue
						default:
							vInfo, _ := validatorMap[strings.ToLower(d.Name)]
							argInfo.Validators = append(argInfo.Validators, MetaInfo{
								Name: capitalize(d.Name),
								Doc:  vInfo.Doc,
								Args: extractAndPadArgs(d.Name, d.Args, validatorMap, &ctx.Validators, nil, "input.", ctx.ModelMap),
							})
						}
					}
					if ref, ok := ctx.ModelMap[arg.Type.Name]; ok {
						if !ref.IsInput {
							return fmt.Errorf("语义错误：接口 [%s %s] 的参数引用的模型 '%s' 是输出模型 (type)，接口入参必须使用专门定义的输入模型 (input) 以保持出入参结构的严格分离", ep.Method, ep.Path, arg.Type.Name)
						}
						argInfo.RefModel = ref
					}
					args = append(args, argInfo)
				}

				// 语义校验：如果存在匿名参数，则必须是唯一的参数
				for _, arg := range ep.Args {
					if arg.Name == "" && len(ep.Args) > 1 {
						return fmt.Errorf("端点 %s 语义错误: 匿名参数 (顶级 Payload) 只能作为唯一参数使用，不可与其他参数混用", ep.Name)
					}
				}

				isSingleBodyArg := len(args) == 1 && args[0].Name != "" && args[0].RefModel == nil &&
					(args[0].Source == "Body" || args[0].Source == "Form") &&
					method.Method != "GET"

				if len(args) == 1 && args[0].Name == "" {
					if args[0].RefModel != nil {
						method.InputName = args[0].RefModel.Name
					} else {
						method.InputName = strings.TrimPrefix(args[0].GoType, "*")
					}
					method.InputGoType = args[0].GoType
					method.IsInputPointer = strings.HasPrefix(args[0].GoType, "*")
					method.IsArgsWrapped = false
					method.Args = args
				} else if len(args) == 1 && args[0].RefModel != nil && (args[0].Source == "Body" || (ep.Method == "GET" && !args[0].IsScalar && !args[0].IsEnum)) {
					method.InputName = args[0].RefModel.Name
					method.InputGoType = args[0].GoType
					method.IsInputPointer = strings.HasPrefix(args[0].GoType, "*")
					method.IsArgsWrapped = false
					method.Args = args
				} else if len(args) > 1 || isSingleBodyArg {
					inputModelName := ep.Name + "Args"
					inputModel := &ModelInfo{Name: inputModelName, IsInput: true, Module: modName}
					for _, arg := range args {
						inputModel.Fields = append(inputModel.Fields, ModelField{
							Name:           arg.GoName,
							JSONName:       arg.Name,
							Alias:          arg.Alias,
							Doc:            arg.Doc,
							Type:           arg.Type,
							GoType:         arg.GoType,
							IsScalar:       arg.IsScalar,
							IsEnum:         arg.IsEnum,
							ScalarModel:    arg.ScalarModel,
							BaseGoType:     arg.BaseGoType,
							OriginalType:   arg.Type,
							Tag:            generateTags(arg.Name, ctx.Config, arg.Alias),
							Source:         arg.Source,
							RefModel:       arg.RefModel,
							Validators:     arg.Validators,
							ItemValidators: arg.ItemValidators,
						})
						if arg.IsScalar || (arg.RefModel != nil && arg.RefModel.HasScalar) {
							inputModel.HasScalar = true
						}
						if arg.RefModel != nil && arg.RefModel.HasUnion {
							inputModel.HasUnion = true
						}
					}
					populateModelFieldMeta(inputModel)
					method.InputName = inputModelName
					method.InputGoType = "*" + inputModelName
					method.IsInputPointer = true
					method.Args = args
					method.IsArgsWrapped = true
					ctx.Models = append(ctx.Models, inputModel)
					ctx.ModelMap[inputModelName] = inputModel
				} else if len(args) == 1 {
					method.InputName = ""
					method.InputGoType = ""
					method.IsInputPointer = false
					method.Args = args
					method.IsArgsWrapped = false
				} else {
					method.InputName = ""
					method.InputGoType = ""
					method.IsInputPointer = false
					method.Args = nil
					method.IsArgsWrapped = false
				}

				// 检测是否有输入参数（排除空结构体）
				method.HasInput = false
				if inputModel, ok := ctx.ModelMap[method.InputName]; ok {
					method.InputModel = inputModel
					if len(inputModel.Fields) > 0 {
						method.HasInput = true
					}
					if inputModel.HasUnion {
						method.HasUnion = true
					}
				} else if len(args) == 1 && args[0].Name == "" {
					method.HasInput = true
				}

				if returnModel, ok := ctx.ModelMap[method.InnerReturnType]; ok {
					method.ReturnModel = returnModel
				} else if ep.ReturnType != nil {
					// InnerReturnType is the go type name, maybe pointer. We should use ep.ReturnType.Name for lookup
					if returnModel, ok := ctx.ModelMap[ep.ReturnType.Name]; ok {
						method.ReturnModel = returnModel
					} else if len(ep.ReturnType.TypeArgs) > 0 {
						if returnModel, ok := ctx.ModelMap[ep.ReturnType.TypeArgs[0].Name]; ok {
							method.ReturnModel = returnModel
						}
					}
				}

				// 提取 [seal=...] 元数据（物理传输入参加解封信封）
				if inEnvName, typeArgs, found := metaGetSeal(ep.RequestMeta); found {
					method.InSealChain = []string{inEnvName}
					method.InSealGoType = inEnvName
					if envModel, ok := ctx.ModelMap[inEnvName]; ok {
						method.InEnvelopeModel = envModel
						if len(envModel.TypeParams) > 0 {
							method.InSealGoType = inEnvName + "[any]"
						}
					}
					if len(typeArgs) > 0 {
						var argStrs []string
						for _, targ := range typeArgs {
							argStrs = append(argStrs, formatTypeRef(targ))
						}
						method.InnerInputName = strings.Join(argStrs, ", ")
					} else {
						if method.InputName != "" {
							method.InnerInputName = method.InputName
						} else if len(args) == 1 && args[0].RefModel != nil {
							method.InnerInputName = args[0].RefModel.Name
						}
					}
				}

				// 提取 [seal=...] 元数据（物理传输出参加解封信封）
				if outEnvName, typeArgs, found := metaGetSeal(ep.ResponseMeta); found {
					method.OutSealChain = []string{outEnvName}
					method.OutSealGoType = outEnvName
					if envModel, ok := ctx.ModelMap[outEnvName]; ok {
						method.OutEnvelopeModel = envModel
						if len(envModel.TypeParams) > 0 {
							method.OutSealGoType = outEnvName + "[any]"
						}
					}
					method.IsReturnSealed = true
					if len(typeArgs) > 0 {
						var argStrs []string
						for _, targ := range typeArgs {
							argStrs = append(argStrs, formatTypeRef(targ))
						}
						method.OutPayloadDSL = strings.Join(argStrs, ", ")
					} else {
						method.OutPayloadDSL = method.ReturnTypeDSL
					}
				}

				for _, d := range filteredDirectives {
					nameLower := strings.ToLower(d.Name)

					if nameLower == "custombind" {
						method.CustomBind = true
						continue
					}
					if nameLower == "customvalidate" {
						method.CustomValidate = true
						continue
					}

					if nameLower == "consumes" && len(d.Args) > 0 {
						if val := d.Args[0].Value.String; val != nil {
							method.ContentType = *val
						}
						continue
					}
					dInfo, ok := decoratorMap[nameLower]
					if !ok {
						continue
					}

					// 提取配置的权限装饰器中的权限标识
					authDec := strings.TrimPrefix(ctx.Config.Generator.AuthDecorator, "@")
					if authDec != "" && strings.EqualFold(d.Name, authDec) {
						permissionVal := ""
						authParam := strings.TrimPrefix(ctx.Config.Generator.AuthParamName, "@")

						// 检查是否显式标记为仅登录模式 (如 @auth(true) 或 @auth(login_only: true))
						isLoginOnly := false

						if authParam != "" {
							// 寻找匹配指定参数名的参数值，同时兼容没有写参数名的位置参数
							for idx, arg := range d.Args {
								paramName := arg.Name
								if paramName == "" && idx < len(dInfo.Args) {
									paramName = dInfo.Args[idx].Name
								}

								// 检查是否包含 login_only 等仅登录免权限标记
								if strings.EqualFold(paramName, "login_only") || strings.EqualFold(paramName, "loginonly") {
									if arg.Value.Ident != nil && *arg.Value.Ident == "true" {
										isLoginOnly = true
									}
								}

								if strings.EqualFold(paramName, authParam) {
									if arg.Value.String != nil {
										permissionVal = *arg.Value.String
									} else if arg.Value.Ident != nil && *arg.Value.Ident != "true" && *arg.Value.Ident != "false" {
										permissionVal = *arg.Value.Ident
									}
								}
							}
						} else {
							// 若未配置参数名：遍历参数寻找权限码或布尔开关
							for idx, arg := range d.Args {
								paramName := arg.Name
								if paramName == "" && idx < len(dInfo.Args) {
									paramName = dInfo.Args[idx].Name
								}
								paramType := ""
								if idx < len(dInfo.Args) {
									paramType = dInfo.Args[idx].Type
								}

								isBool := strings.EqualFold(paramType, "Boolean") || strings.EqualFold(paramType, "bool")
								if arg.Value.Ident != nil && (*arg.Value.Ident == "true" || *arg.Value.Ident == "false") {
									isBool = true
								}

								if isBool {
									if arg.Value.Ident != nil && *arg.Value.Ident == "true" {
										// 布尔值为 true，且形参名为 login_only 或未指定形参名(如 @auth(true))，判定为仅登录放行模式
										if strings.EqualFold(paramName, "login_only") || strings.EqualFold(paramName, "loginonly") || paramName == "" || len(d.Args) == 1 {
											isLoginOnly = true
										}
									}
								} else {
									// 非布尔类型，提取作为权限码
									if permissionVal == "" {
										if arg.Value.String != nil {
											permissionVal = *arg.Value.String
										} else if arg.Value.Ident != nil && *arg.Value.Ident != "true" && *arg.Value.Ident != "false" {
											permissionVal = *arg.Value.Ident
										}
									}
								}
							}
						}

						if isLoginOnly {
							method.Permission = ""
						} else {
							if permissionVal == "" {
								permissionVal = strings.ToLower(modName + "." + ep.Name)
							}
							method.Permission = permissionVal
						}
					}

					meta := MetaInfo{
						Name:          capitalize(d.Name),
						Doc:           dInfo.Doc,
						Stage:         dInfo.Stage,
						IsSpecialized: dInfo.IsSpecialized,
						Args:          extractAndPadArgs(d.Name, d.Args, decoratorMap, &ctx.Decorators, nil, "", ctx.ModelMap),
					}

					// 检查使用处是否覆盖了 scope
					if scope, ok := metaGet(d.Meta, "scope"); ok {
						if strings.ToLower(scope) == "specialized" {
							meta.IsSpecialized = true
						}
					}

					if meta.IsSpecialized {
						meta.MethodName = ep.Name
						meta.InputType = method.InputName
						meta.ReturnType = method.InnerReturnType

						// 按模块收集特化装饰器
						ctx.ModuleSpecializedDecorators[modName] = append(ctx.ModuleSpecializedDecorators[modName], meta)
					}

					switch dInfo.Stage {
					case "invoke":
						method.InvokeDecorators = append(method.InvokeDecorators, meta)
					case "response":
						method.ResponseDecorators = append(method.ResponseDecorators, meta)
					default:
						method.RequestDecorators = append(method.RequestDecorators, meta)
					}
				}

				// 请求 Content-Type：RequestMeta[ctype] > 自动推断（含文件检测）> 默认
				sourceSymbol := ""
				ctypeExplicit := false // 用户是否明确指定了 ctype
				if v, ok := metaGet(ep.RequestMeta, "ctype"); ok {
					sourceSymbol = v
					ctypeExplicit = true
				}

				m := method.Method
				if m == "POST" || m == "PUT" || m == "PATCH" || m == "DELETE" {
					// 检测 input 中是否含有 File 字段（File 字段必须使用 multipart）
					hasFile := false
					for _, arg := range method.Args {
						// arg.GoType 是 Go 物理类型（如 "*multipart.FileHeader"），覆盖顶层和 input struct 场景
						if strings.Contains(arg.GoType, "multipart.FileHeader") || strings.HasPrefix(arg.Type, "File") {
							hasFile = true
						}
						if arg.RefModel != nil && hasFileInModel(arg.RefModel, ctx.ModelMap) {
							hasFile = true
						}
					}

					if ctypeExplicit {
						// 用户明确指定了 ctype，校验与 File 字段的兼容性
						ctypeLower := strings.ToLower(sourceSymbol)
						isJsonCtype := ctypeLower == "json" || ctypeLower == "application/json"
						isFormCtype := ctypeLower == "form" || ctypeLower == "application/x-www-form-urlencoded"
						if isJsonCtype && hasFile {
							return fmt.Errorf("语义错误：接口 [%s %s] 的 input 中包含 File 字段，不能与 ctype=json 同时使用。File 字段必须通过 multipart/form-data 传输，请将 ctype 改为 multipart", ep.Method, ep.Path)
						}
						if isFormCtype && hasFile {
							return fmt.Errorf("语义错误：接口 [%s %s] 的 input 中包含 File 字段，不能与 ctype=form（application/x-www-form-urlencoded）同时使用。文件上传必须使用 multipart/form-data，请将 ctype 改为 multipart", ep.Method, ep.Path)
						}
					} else {
						// 用户未指定 ctype，自动推断：有 File 字段则升级为 multipart
						if hasFile {
							sourceSymbol = "multipart"
						}
					}
				}

				if sourceSymbol == "" {
					sourceSymbol = conf.Generator.DefaultContentType
				}
				if sourceSymbol == "" {
					sourceSymbol = "json"
				}
				method.RequestContentType = sourceSymbol

				switch strings.ToLower(sourceSymbol) {
				case "json", "application/json":
					method.ContentType = "Source" + capitalize("json")
					method.MimeType = "application/json"
				case "form", "application/x-www-form-urlencoded":
					method.ContentType = "Source" + capitalize("form")
					method.MimeType = "application/x-www-form-urlencoded"
				case "multipart", "multipart/form-data":
					method.ContentType = "Source" + capitalize("multipart")
					method.MimeType = "multipart/form-data"
				default:
					found := false
					for alias, spec := range conf.Generator.ContentTypes {
						if alias == sourceSymbol {
							method.ContentType = "Source" + capitalize(alias)
							method.MimeType = spec.MIME
							found = true
							break
						}
					}
					if !found {
						method.ContentType = fmt.Sprintf("engine.BodySource(%q)", sourceSymbol)
						method.MimeType = sourceSymbol
					}
				}
				// 检查是否有任何校验逻辑或枚举自检，决定是否生成校验区块和校验方法调用
				hasValidation := false
				for _, arg := range method.Args {
					if len(arg.Validators) > 0 || len(arg.ItemValidators) > 0 || arg.IsEnum {
						hasValidation = true
						break
					}
					if arg.RefModel != nil {
						for _, f := range arg.RefModel.Fields {
							if len(f.Validators) > 0 || len(f.ItemValidators) > 0 || f.IsEnum {
								hasValidation = true
								break
							}
						}
					}
					if hasValidation {
						break
					}
				}
				method.HasValidation = hasValidation

				method.HasScalar = method.HasScalar || (isReturnWrapped && method.InnerReturnModel != nil && method.InnerReturnModel.HasScalar)
				method.HasScalar = method.HasScalar || (method.ReturnModel != nil && method.ReturnModel.HasScalar)

				// 检查参数和输入模型中是否有标量
				if method.InputModel != nil && method.InputModel.HasScalar {
					method.HasScalar = true
				}
				for _, arg := range method.Args {
					if arg.IsScalar || ctx.Enums[arg.Type] != nil {
						method.HasScalar = true
					}
				}

				if method.HasValidation {
					method.ValidationCode = generateValidationCode(&method)
				}

				group.Endpoints = append(group.Endpoints, method)
			}

			found := false
			for i := range ctx.Modules {
				if ctx.Modules[i].Name == modName {
					ctx.Modules[i].Groups = append(ctx.Modules[i].Groups, group)
					found = true
					break
				}
			}
			if !found {
				ctx.Modules = append(ctx.Modules, ModuleInfo{Name: modName, Groups: []GroupInfo{group}})
			}
		}
	}

	// 将收集到的特化装饰器分配到各模块
	for i := range ctx.Modules {
		if decs, ok := ctx.ModuleSpecializedDecorators[ctx.Modules[i].Name]; ok {
			// 去重
			seen := make(map[string]bool)
			for _, d := range decs {
				key := fmt.Sprintf("%s_%s_%s", d.Stage, d.Name, d.MethodName)
				if !seen[key] {
					ctx.Modules[i].SpecializedDecorators = append(ctx.Modules[i].SpecializedDecorators, d)
					seen[key] = true
				}
			}
		}
	}

	// 收集全系统权限标识字典（基于权限标识全局唯一去重与智能代表仲裁）
	authDec := strings.TrimPrefix(ctx.Config.Generator.AuthDecorator, "@")
	if authDec != "" {
		type permCandidate struct {
			define PermDefine
			score  int
			order  int
		}

		// 预先建立模块名索引集合（不区分大小写匹配）
		knownModules := make(map[string]string)
		for _, mod := range ctx.Modules {
			knownModules[strings.ToLower(mod.Name)] = strings.ToLower(mod.Name)
		}

		candidates := make(map[string]*permCandidate)
		var permOrder []string
		orderCounter := 0

		for _, mod := range ctx.Modules {
			modLower := strings.ToLower(mod.Name)
			for _, grp := range mod.Groups {
				for _, ep := range grp.Endpoints {
					if ep.Permission == "" {
						continue
					}

					permKey := strings.ToLower(ep.Permission)

					// 1. 判定原生归属模块 (Module)
					// 前缀归属原则：从权限码中提取首段命名空间 (如 authcenter.updatesysrole 或 system:user:list)
					ownerModule := modLower
					var prefix, action string
					if sepIdx := strings.IndexAny(permKey, ".:"); sepIdx != -1 {
						prefix = permKey[:sepIdx]
						action = permKey[sepIdx+1:]
					} else {
						action = permKey
					}

					if prefix != "" {
						if m, ok := knownModules[prefix]; ok {
							ownerModule = m
						}
					}

					// 2. 判定 Title
					docText := strings.TrimSpace(ep.Doc)
					docText = strings.ReplaceAll(docText, "\r\n", " ")
					docText = strings.ReplaceAll(docText, "\n", " ")
					docText = strings.ReplaceAll(docText, "\r", " ")

					titleText := extractTitle(ep.Doc, 30)

					// 3. 计算候选人代表权重 Score
					score := 0
					if modLower == ownerModule {
						score += 200 // 第一优先级：端点所属模块与权限前缀/归属模块一致
					}

					// 端点名与权限动作名精确匹配 (如 ListSysDictType 与 listsysdicttype)
					epNameLower := strings.ToLower(ep.Name)
					cleanAction := strings.ReplaceAll(strings.ReplaceAll(action, ".", ""), ":", "")
					if epNameLower == cleanAction || epNameLower == permKey {
						score += 100 // 主端点完全契合
					} else if strings.Contains(epNameLower, cleanAction) || strings.Contains(cleanAction, epNameLower) {
						score += 50 // 包含匹配
					}

					if titleText != "" {
						score += 50 // 注释非空
					}

					// 列表/查询类主入口权重微调
					if strings.HasPrefix(epNameLower, "list") || strings.HasPrefix(epNameLower, "get") {
						score += 10
					}

					if existing, exists := candidates[permKey]; !exists {
						orderCounter++
						candidates[permKey] = &permCandidate{
							define: PermDefine{
								Module: ownerModule,
								Perm:   ep.Permission,
								Title:  titleText,
								Doc:    docText,
							},
							score: score,
							order: orderCounter,
						}
						permOrder = append(permOrder, permKey)
					} else {
						// 动态仲裁：如果新候选人权重更高，更新为更优的 Title/Doc/Module
						if score > existing.score {
							existing.score = score
							existing.define.Title = titleText
							existing.define.Doc = docText
							if modLower == ownerModule {
								existing.define.Module = ownerModule
							}
						}
					}
				}
			}
		}

		for _, k := range permOrder {
			if c, ok := candidates[k]; ok {
				ctx.SystemPerms = append(ctx.SystemPerms, c.define)
			}
		}
	}

	// 智能推导并应用各模型的结构体 Tag（根据 API 入参和出参实际使用的 ctype / etype）
	inferAndApplyModelTags(ctx)
	collectSealModels(ctx)

	return renderAll(ctx, targetDir)
}

func collectSealModels(ctx *DataContext) {
	sealMap := make(map[string]*ModelInfo)
	for _, mod := range ctx.Modules {
		for _, grp := range mod.Groups {
			for _, ep := range grp.Endpoints {
				for _, envName := range ep.InSealChain {
					if m, ok := ctx.ModelMap[envName]; ok {
						sealMap[envName] = m
					} else {
						sealMap[envName] = &ModelInfo{Name: envName}
					}
				}
				for _, envName := range ep.OutSealChain {
					if m, ok := ctx.ModelMap[envName]; ok {
						sealMap[envName] = m
					} else {
						sealMap[envName] = &ModelInfo{Name: envName}
					}
				}
			}
		}
	}
	var names []string
	for k := range sealMap {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		ctx.SealModels = append(ctx.SealModels, sealMap[name])
	}
}

// extractTitle 从注释中提取简洁的 Title（首行/首句 + 最大长度限制）
func extractTitle(doc string, maxLen int) string {
	doc = strings.TrimSpace(doc)
	if doc == "" {
		return ""
	}

	// 1. 取第一行非空内容
	lines := strings.Split(doc, "\n")
	firstLine := ""
	for _, l := range lines {
		l = strings.TrimSpace(l)
		l = strings.TrimPrefix(l, "//")
		l = strings.TrimSpace(l)
		if l != "" {
			firstLine = l
			break
		}
	}
	if firstLine == "" {
		return ""
	}

	// 2. 按首个断句标点截断（。 ； . ; ! ? ！）
	delimiters := []rune{'。', '；', ';', '!', '?', '！'}
	runes := []rune(firstLine)
	cutoff := len(runes)

	for i, r := range runes {
		// 英文句号需要判断非小数点（如 1.0）
		if r == '.' {
			if i+1 < len(runes) && runes[i+1] >= '0' && runes[i+1] <= '9' {
				continue
			}
			cutoff = i
			break
		}
		for _, d := range delimiters {
			if r == d {
				cutoff = i
				break
			}
		}
		if cutoff != len(runes) {
			break
		}
	}

	titleRunes := runes[:cutoff]

	// 3. 长度超限保护
	if maxLen <= 0 {
		maxLen = 30
	}
	if len(titleRunes) > maxLen {
		titleRunes = titleRunes[:maxLen]
	}

	return strings.TrimSpace(string(titleRunes))
}

// inferAndApplyModelTags 智能按需推导模型 Tag，避免盲目全量输出不相关的协议标签
func inferAndApplyModelTags(ctx *DataContext) {
	// 记录每个 Model 需要生成的 Tag 集合 (例如 "json", "form", "xml")
	modelRequiredTags := make(map[string]map[string]bool)

	// 获取全局默认 Content-Type
	defaultCType := ctx.Config.Generator.DefaultContentType
	if defaultCType == "" {
		defaultCType = "json"
	}

	// 递归标记模型及其所有子模型和多态 Case 模型
	var markModelTags func(m *ModelInfo, tag string, visited map[string]bool)
	markModelTags = func(m *ModelInfo, tag string, visited map[string]bool) {
		if m == nil || visited[m.Name] {
			return
		}
		visited[m.Name] = true
		if modelRequiredTags[m.Name] == nil {
			modelRequiredTags[m.Name] = make(map[string]bool)
		}
		modelRequiredTags[m.Name][tag] = true

		for _, f := range m.Fields {
			if f.RefModel != nil {
				markModelTags(f.RefModel, tag, visited)
			}
			if f.UnionModel != nil {
				for _, c := range f.UnionModel.Cases {
					if caseModel := ctx.ModelMap[c.Type]; caseModel != nil {
						markModelTags(caseModel, tag, visited)
					}
				}
			}
		}
	}

	// 1. 默认所有模型都支持默认的 ContentType (如 json)
	for _, m := range ctx.Models {
		if modelRequiredTags[m.Name] == nil {
			modelRequiredTags[m.Name] = make(map[string]bool)
		}
		modelRequiredTags[m.Name][resolveTagAlias(defaultCType, ctx.Config)] = true
	}

	// 2. 遍历所有端点，收集每个模型在各端点中的实际请求与响应 Content-Type
	for _, mod := range ctx.Modules {
		for _, grp := range mod.Groups {
			for _, ep := range grp.Endpoints {
				// 请求入参所使用的 Tag
				reqTag := resolveTagAlias(ep.RequestContentType, ctx.Config)
				if ep.InputModel != nil {
					markModelTags(ep.InputModel, reqTag, make(map[string]bool))
				}
				for _, arg := range ep.Args {
					if arg.RefModel != nil {
						markModelTags(arg.RefModel, reqTag, make(map[string]bool))
					}
				}

				// 成功响应出参所使用的 Tag
				respTag := resolveTagAlias(ep.ResponseContentType, ctx.Config)
				if ep.ReturnModel != nil {
					markModelTags(ep.ReturnModel, respTag, make(map[string]bool))
				}
				if ep.InnerReturnModel != nil {
					markModelTags(ep.InnerReturnModel, respTag, make(map[string]bool))
				}
				// 成功响应包装器所使用的 Tag
				if ep.IsReturnWrapped && ep.ReturnTypeBase != "" {
					if wrapModel := ctx.ModelMap[ep.ReturnTypeBase]; wrapModel != nil {
						markModelTags(wrapModel, respTag, make(map[string]bool))
					}
				} else if !ep.IsNoWrap && ep.ErrorTypeBase != "" {
					if wrapModel := ctx.ModelMap[ep.ErrorTypeBase]; wrapModel != nil {
						markModelTags(wrapModel, respTag, make(map[string]bool))
					}
				}

				// 错误响应出参所使用的 Tag
				errTag := resolveTagAlias(ep.ErrorContentType, ctx.Config)
				if ep.ErrorType != "" {
					if errModel := ctx.ModelMap[ep.ErrorType]; errModel != nil {
						markModelTags(errModel, errTag, make(map[string]bool))
					}
				}
				if ep.IsErrorWrapped && ep.ErrorTypeBase != "" {
					if wrapModel := ctx.ModelMap[ep.ErrorTypeBase]; wrapModel != nil {
						markModelTags(wrapModel, errTag, make(map[string]bool))
					}
				}
			}
		}
	}

	// 3. 为所有模型的字段统一应用精准计算后的 Tag
	for _, m := range ctx.Models {
		reqTags := modelRequiredTags[m.Name]
		for i := range m.Fields {
			m.Fields[i].Tag = generateModelFieldTags(m.Fields[i].JSONName, ctx.Config, reqTags, m.Fields[i].Alias)
		}
	}
}

func extractAndPadArgs(name string, dArgs []parser.DirectiveArg, defMap map[string]MetaInfo, defSlice *[]MetaInfo, modelContext *ModelInfo, prefix string, fullModelMap map[string]*ModelInfo) []ModelField {
	def, ok := defMap[strings.ToLower(name)]
	if !ok {
		var res []ModelField
		for _, a := range dArgs {
			paramType := "string"
			res = append(res, ModelField{Name: capitalize(a.Name), GoValue: formatValue(a.Value, "", modelContext, prefix, fullModelMap), Type: paramType})
		}
		newMeta := MetaInfo{Name: capitalize(name), Args: res}
		defMap[strings.ToLower(name)] = newMeta
		if defSlice != nil {
			*defSlice = append(*defSlice, newMeta)
		}
		return res
	}

	var res []ModelField
	for _, defArg := range def.Args {
		found := false
		for _, a := range dArgs {
			if strings.EqualFold(a.Name, defArg.Name) || a.Name == "" {
				res = append(res, ModelField{Name: defArg.Name, GoValue: formatValue(a.Value, defArg.Type, modelContext, prefix, fullModelMap)})
				found = true
				break
			}
		}
		if !found {
			val := "nil"
			if !strings.HasPrefix(defArg.Type, "*") {
				switch defArg.Type {
				case "string":
					val = "\"\""
				case "int":
					val = "0"
				case "bool":
					val = "false"
				case "float64":
					val = "0.0"
				}
			}
			res = append(res, ModelField{Name: defArg.Name, GoValue: val})
		}
	}
	return res
}

func formatValue(val parser.Value, targetType string, modelContext *ModelInfo, prefix string, fullModelMap map[string]*ModelInfo) string {
	var raw string
	if val.String != nil {
		raw = *val.String
	} else if val.Ident != nil {
		raw = *val.Ident
	} else if val.Int != nil {
		return fmt.Sprintf("%d", *val.Int)
	} else if val.List != nil {
		var items []string
		for _, item := range val.List {
			items = append(items, formatValue(*item, "", modelContext, prefix, fullModelMap))
		}
		res := "[]string{" + strings.Join(items, ", ") + "}"
		if strings.HasPrefix(targetType, "*[]") {
			return "&" + res
		}
		return res
	} else {
		return "nil"
	}

	if strings.Contains(targetType, "any") && modelContext != nil && raw != "" {
		if modelContext != nil {
			parts := strings.Split(raw, ".")
			currentModel := modelContext
			goPath := prefix

			valid := true
			for i, part := range parts {
				foundField := false
				for _, f := range currentModel.Fields {
					if strings.EqualFold(f.Name, part) {
						goPath += f.Name
						if i < len(parts)-1 {
							goPath += "."
							if nextModel, ok := fullModelMap[strings.Trim(f.OriginalType, "*[]! ")]; ok {
								currentModel = nextModel
								foundField = true
								break
							} else {
								valid = false
								break
							}
						}
						foundField = true
						break
					}
				}
				if !foundField {
					valid = false
					break
				}
			}
			if valid {
				return goPath
			}
		}
	}

	if val.String != nil {
		return "\"" + *val.String + "\""
	}
	return raw
}

func renderAll(ctx *DataContext, targetDir string) error {
	if err := validateModelCycles(ctx); err != nil {
		return err
	}
	moduleFiles := make(map[string]string, len(ctx.Modules)+1)
	moduleFiles["engine.gen.go"] = "核心引擎"
	for _, mod := range ctx.Modules {
		name := strings.ToLower(mod.Name) + ".gen.go"
		if owner, exists := moduleFiles[name]; exists {
			return fmt.Errorf("模块 %q 与 %q 的输出文件冲突: %s", mod.Name, owner, name)
		}
		moduleFiles[name] = mod.Name
	}
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return err
	}

	for _, m := range ctx.Models {
		if m.IsWrapper {
			continue
		}
		matched := false
		for i := range ctx.Modules {
			if ctx.Modules[i].Name == m.Module {
				ctx.Modules[i].Models = append(ctx.Modules[i].Models, m)
				matched = true
				break
			}
		}
		if !matched {
			ctx.GlobalModels = append(ctx.GlobalModels, m)
		}
	}

	for _, e := range ctx.OrderedEnums {
		matched := false
		for i := range ctx.Modules {
			if ctx.Modules[i].Name == e.Module {
				ctx.Modules[i].Enums = append(ctx.Modules[i].Enums, e)
				matched = true
				break
			}
		}
		if !matched {
			ctx.GlobalEnums = append(ctx.GlobalEnums, e)
		}
	}

	funcMap := template.FuncMap{
		"ToLower":    strings.ToLower,
		"Title":      capitalize,
		"capitalize": capitalize,
		"HasPrefix":  strings.HasPrefix,
		"Replace":    strings.ReplaceAll,
		"FormatComment": func(doc, indent string) string {
			doc = strings.TrimSpace(doc)
			if doc == "" {
				return ""
			}
			lines := strings.Split(doc, "\n")
			var res []string
			for _, line := range lines {
				trimmed := strings.TrimRight(line, " \t\r")
				if trimmed == "" {
					res = append(res, indent+"//")
				} else {
					res = append(res, indent+"// "+trimmed)
				}
			}
			return strings.Join(res, "\n")
		},
		"ParseParam": func(target, val, goType string, errHandler ...string) string {
			isPointer := strings.HasPrefix(goType, "*")
			baseType := goType
			if isPointer {
				baseType = goType[1:]
			}

			// 默认使用 "return err"
			failStmt := "return err"
			if len(errHandler) > 0 && errHandler[0] != "" {
				failStmt = errHandler[0]
			}

			var parseFunc string
			var typeCast string
			switch baseType {
			case "string":
				if isPointer {
					return fmt.Sprintf("%s = &%s", target, val)
				}
				return fmt.Sprintf("%s = %s", target, val)
			case "int":
				parseFunc = "IntFromParam"
			case "int32":
				parseFunc = "Int64FromParam"
				typeCast = "int32"
			case "int64":
				parseFunc = "Int64FromParam"
			case "uint":
				parseFunc = "Int64FromParam"
				typeCast = "uint"
			case "uint64":
				parseFunc = "Int64FromParam"
				typeCast = "uint64"
			case "float64":
				parseFunc = "FloatFromParam"
			case "bool":
				parseFunc = "BoolFromParam"
			default:
				// Fallback to error for unknown types
				return fmt.Sprintf("// 不支持的基础数据类型: %s\n%s", baseType, strings.ReplaceAll(failStmt, "err", fmt.Sprintf("fmt.Errorf(\"未支持的参数物理类型: %%s\", %q)", baseType)))
			}

			if isPointer {
				if typeCast != "" {
					return fmt.Sprintf("if v, err := %s(%s); err == nil { v2 := %s(v); %s = &v2 } else { %s }", parseFunc, val, typeCast, target, failStmt)
				}
				return fmt.Sprintf("if v, err := %s(%s); err == nil { v2 := v; %s = &v2 } else { %s }", parseFunc, val, target, failStmt)
			}
			if typeCast != "" {
				return fmt.Sprintf("if v, err := %s(%s); err == nil { %s = %s(v) } else { %s }", parseFunc, val, target, typeCast, failStmt)
			}
			return fmt.Sprintf("if v, err := %s(%s); err == nil { %s = v } else { %s }", parseFunc, val, target, failStmt)
		},
	}

	engineT, err := template.New("engine").Funcs(funcMap).Parse(engineTmpl)
	if err != nil {
		return fmt.Errorf("解析引擎核心模板失败: %v", err)
	}
	var buf bytes.Buffer
	if err := engineT.Execute(&buf, ctx); err != nil {
		return fmt.Errorf("渲染引擎核心模板失败: %v", err)
	}
	formatted, err := imports.Process(filepath.Join(targetDir, "engine.gen.go"), buf.Bytes(), nil)
	if err != nil {
		return fmt.Errorf("格式化 engine.gen.go: %w", err)
	}
	type generatedFile struct {
		name string
		data []byte
	}
	outputs := []generatedFile{{name: "engine.gen.go", data: formatted}}

	modT, err := template.New("module").Funcs(funcMap).Parse(moduleTmpl)
	if err != nil {
		return fmt.Errorf("解析模块生成模板失败: %v", err)
	}
	for _, mod := range ctx.Modules {
		modCtx := &ModuleRenderContext{
			Version:      Version,
			Package:      ctx.Package,
			Config:       ctx.Config,
			Module:       mod,
			ExtraImports: append(ctx.ExtraImports, "strconv"),
		}
		var buf bytes.Buffer
		if err := modT.Execute(&buf, modCtx); err != nil {
			return fmt.Errorf("渲染模块 '%s' 模板失败: %v", mod.Name, err)
		}
		name := strings.ToLower(mod.Name) + ".gen.go"
		formatted, err := imports.Process(filepath.Join(targetDir, name), buf.Bytes(), nil)
		if err != nil {
			return fmt.Errorf("格式化 %s: %w", name, err)
		}
		outputs = append(outputs, generatedFile{name: name, data: formatted})
	}

	for _, output := range outputs {
		if err := os.WriteFile(filepath.Join(targetDir, output.name), output.data, 0644); err != nil {
			return fmt.Errorf("写入 %s: %w", output.name, err)
		}
	}
	if ctx.Config.Generator.EnableApiDocs {
		if err := generateApiDocs(ctx, targetDir); err != nil {
			return err
		}
	}
	return removeStaleGeneratedFiles(targetDir, moduleFiles)
}

func removeStaleGeneratedFiles(targetDir string, current map[string]string) error {
	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		lowerName := strings.ToLower(name)
		if _, exists := current[lowerName]; exists || !strings.HasSuffix(lowerName, ".gen.go") || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(targetDir, name)
		content, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("读取 %s: %w", path, err)
		}
		header, _, _ := bytes.Cut(content, []byte("\n"))
		header = bytes.TrimSuffix(header, []byte("\r"))
		if !bytes.HasPrefix(header, []byte("// Code generated by github.com/xslasd/resgen ")) ||
			!bytes.HasSuffix(header, []byte(". DO NOT EDIT.")) {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("删除旧生成文件 %s: %w", path, err)
		}
	}
	return nil
}

func validateModelCycles(ctx *DataContext) error {
	active := make(map[string]bool)
	complete := make(map[string]bool)
	var visit func(*ModelInfo) error
	visit = func(model *ModelInfo) error {
		if complete[model.Name] {
			return nil
		}
		active[model.Name] = true
		for _, field := range model.Fields {
			next := ctx.ModelMap[field.GoType]
			if next == nil {
				continue
			}
			if active[next.Name] {
				return fmt.Errorf("模型 %s 的字段 %s 按值引用 %s，形成递归结构", model.Name, field.Name, next.Name)
			}
			if err := visit(next); err != nil {
				return err
			}
		}
		delete(active, model.Name)
		complete[model.Name] = true
		return nil
	}
	for _, model := range ctx.Models {
		if err := visit(model); err != nil {
			return err
		}
	}
	return nil
}

func populateModelFieldMeta(m *ModelInfo) {
	for i := range m.Fields {
		field := &m.Fields[i]
		field.IsArray = strings.Contains(field.GoType, "[]")
		field.IsPointer = strings.HasPrefix(field.GoType, "*")
		field.IsArrayElementPointer = field.IsArray && strings.HasPrefix(strings.TrimPrefix(field.GoType, "*"), "[]*")

		if field.IsScalar {
			goTypeDTO := field.BaseGoType
			if strings.HasPrefix(field.GoType, "*") && !strings.HasPrefix(goTypeDTO, "*") {
				goTypeDTO = "*" + goTypeDTO
			}
			field.GoTypeDTO = goTypeDTO
		} else if field.RefModel != nil && field.RefModel.HasScalar {
			field.GoTypeDTO = strings.ReplaceAll(field.GoType, field.RefModel.Name, field.RefModel.Name+"DTO")
		} else {
			field.GoTypeDTO = field.GoType
		}
	}
}

func hasFileInModel(m *ModelInfo, modelMap map[string]*ModelInfo) bool {
	for _, f := range m.Fields {
		if strings.Contains(f.Type, "multipart.FileHeader") || strings.Contains(f.GoType, "multipart.FileHeader") {
			return true
		}
		cleanType := strings.Trim(f.OriginalType, "*[]! ")
		if ref, ok := modelMap[cleanType]; ok {
			if hasFileInModel(ref, modelMap) {
				return true
			}
		}
	}
	return false
}

func resolveMimeType(symbol string, conf *config.Config) string {
	symbol = strings.ToLower(symbol)
	switch symbol {
	case "json", "application/json":
		return "application/json"
	case "form", "application/x-www-form-urlencoded":
		return "application/x-www-form-urlencoded"
	case "multipart", "multipart/form-data":
		return "multipart/form-data"
	case "xml", "application/xml":
		return "application/xml"
	case "text", "txt", "text/plain":
		return "text/plain"
	case "html", "text/html":
		return "text/html"
	case "pdf", "application/pdf":
		return "application/pdf"
	case "csv", "text/csv":
		return "text/csv"
	case "png", "image/png":
		return "image/png"
	case "jpg", "jpeg", "image/jpeg":
		return "image/jpeg"
	case "gif", "image/gif":
		return "image/gif"
	case "svg", "image/svg+xml":
		return "image/svg+xml"
	case "excel", "xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case "zip", "application/zip":
		return "application/zip"
	case "stream", "bin", "octet-stream", "application/octet-stream":
		return "application/octet-stream"
	}
	if spec, ok := conf.Generator.ContentTypes[symbol]; ok && spec.MIME != "" {
		return spec.MIME
	}
	return symbol
}

func isStreamMime(mime string) bool {
	mime = strings.ToLower(mime)
	if strings.HasPrefix(mime, "image/") || strings.HasPrefix(mime, "audio/") || strings.HasPrefix(mime, "video/") {
		return true
	}
	switch mime {
	case "application/octet-stream", "application/pdf", "text/csv", "application/zip",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"application/vnd.ms-excel", "application/msword",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document":
		return true
	}
	return false
}

// mimeToFuncName 将 MIME 类型转换为 CamelCase 函数名后缀，如 "application/json" -> "Json"
func mimeToFuncName(mime string) string {
	mime = strings.ToLower(mime)
	switch mime {
	case "stream", "application/octet-stream":
		return "Stream"
	case "application/json":
		return "Json"
	case "text/plain":
		return "Text"
	case "text/html":
		return "Html"
	case "application/xml":
		return "Xml"
	case "application/x-www-form-urlencoded":
		return "Form"
	case "multipart/form-data":
		return "Multipart"
	}
	// 对于自定义 MIME，取 "/" 后的部分并 PascalCase
	parts := strings.Split(mime, "/")
	last := parts[len(parts)-1]
	last = strings.ReplaceAll(last, "-", "_")
	parts2 := strings.Split(last, "_")
	var sb strings.Builder
	for _, p := range parts2 {
		if p != "" {
			r := []rune(p)
			r[0] = unicode.ToUpper(r[0])
			sb.WriteString(string(r))
		}
	}
	return sb.String()
}

// addRenderFunc 幂等地往 DataContext 添加一个 RenderFuncInfo
func addRenderFunc(ctx *DataContext, mime string) string {
	name := mimeToFuncName(mime)
	for _, rf := range ctx.RenderFuncs {
		if rf.MimeType == mime {
			return name
		}
	}
	ctx.RenderFuncs = append(ctx.RenderFuncs, RenderFuncInfo{Name: name, MimeType: mime})
	return name
}

// replaceScalarType 将含有自定义标量名称的类型字符串替换为其底层的 BaseType，并去除 Go 物理包前缀（例如 scalars.IntTime -> Int）
func replaceScalarType(rawType string, scalars map[string]*ScalarInfo) string {
	if scalars == nil {
		return rawType
	}
	res := rawType
	for name, info := range scalars {
		if info != nil && info.BaseType != "" {
			res = strings.ReplaceAll(res, name, info.BaseType)
		}
	}
	// 净化 Go 包名前缀，使前端文档纯净无污染
	res = strings.ReplaceAll(res, "scalars.", "")
	return res
}

// cleanDocType 净化模型与字段在文档中的展示类型，消除 Go 指针前缀
func cleanDocType(raw string, original string, scalars map[string]*ScalarInfo) string {
	target := original
	if target == "" {
		target = raw
	}
	target = replaceScalarType(target, scalars)
	target = strings.TrimPrefix(target, "*")
	target = strings.ReplaceAll(target, "*[]", "[]")
	target = strings.ReplaceAll(target, "[*]", "[]")
	return target
}

// generateApiDocs 处理 API 文档的 JSON 和 HTML 生成逻辑
func generateApiDocs(ctx *DataContext, targetDir string) error {
	docsDir := filepath.Join(targetDir, "docs")
	if err := os.MkdirAll(docsDir, 0755); err != nil {
		return fmt.Errorf("创建文档输出目录失败: %v", err)
	}

	defaultCase := ctx.Config.Generator.DefaultCase
	if defaultCase == "" {
		defaultCase = "snake"
	}

	// 1. 收集所有的 Wrapper 名称
	wrappers := make(map[string]bool)
	for _, m := range ctx.Models {
		if m.IsWrapper {
			wrappers[m.Name] = true
		}
	}

	// 2. 深度克隆并补充 Error 版本的 Wrapper 模型（剥离含有泛型 T 等参数的字段，消除错误响应下的 data *T 杂音）
	docCtx := *ctx
	var newModels []*ModelInfo
	for _, m := range ctx.Models {
		mCopy := *m
		mCopy.Fields = make([]ModelField, len(m.Fields))
		for j, f := range m.Fields {
			fCopy := f

			// 为每个字段计算所有已知 ContentType 下的专属 Tag 名称映射
			tagMap := make(map[string]string)
			for alias, spec := range ctx.Config.Generator.ContentTypes {
				cCase := spec.Case
				if cCase == "" {
					cCase = defaultCase
				}
				val := f.Alias
				if val == "" {
					val = formatTagName(f.JSONName, cCase)
				}
				tagMap[alias] = val
				if spec.Tag != "" {
					tagMap[spec.Tag] = val
				}
				if spec.MIME != "" {
					tagMap[spec.MIME] = val
				}
			}
			fCopy.Tags = tagMap

			if f.Alias != "" {
				fCopy.Name = f.Alias
			} else {
				fCopy.Name = formatTagName(f.JSONName, defaultCase)
			}
			fCopy.Type = cleanDocType(f.Type, f.OriginalType, ctx.Scalars)
			fCopy.OriginalType = replaceScalarType(f.OriginalType, ctx.Scalars)
			mCopy.Fields[j] = fCopy
		}
		newModels = append(newModels, &mCopy)

		if m.IsWrapper {
			mError := mCopy
			mError.Name = m.Name + "Error"
			mError.IsWrapper = false
			mError.TypeParams = nil

			// 过滤掉任何包含泛型类型参数（如 T）的字段，保持 Error Wrapper 绝对单纯
			var errFields []ModelField
			for _, f := range mError.Fields {
				hasGeneric := false
				for _, tp := range m.TypeParams {
					if strings.Contains(f.OriginalType, tp) || strings.Contains(f.Type, tp) {
						hasGeneric = true
						break
					}
				}
				if !hasGeneric {
					errFields = append(errFields, f)
				}
			}
			mError.Fields = errFields
			newModels = append(newModels, &mError)
		}
	}
	docCtx.Models = newModels

	// 3. 克隆接口模块并将错误返回类型重定向到专属 Error 响应结构
	docCtx.Modules = make([]ModuleInfo, len(ctx.Modules))
	for i, mod := range ctx.Modules {
		modCopy := mod
		modCopy.Groups = make([]GroupInfo, len(mod.Groups))
		for j, group := range mod.Groups {
			groupCopy := group
			groupCopy.Endpoints = make([]MethodInfo, len(group.Endpoints))
			for k, method := range group.Endpoints {
				methodCopy := method
				methodCopy.ReturnType = cleanDocType(method.ReturnType, method.ReturnTypeDSL, ctx.Scalars)
				methodCopy.ReturnTypeDSL = cleanDocType(method.ReturnTypeDSL, method.ReturnTypeDSL, ctx.Scalars)
				methodCopy.ReturnTypeBase = replaceScalarType(method.ReturnTypeBase, ctx.Scalars)
				methodCopy.InnerReturnType = cleanDocType(method.InnerReturnType, method.InnerReturnType, ctx.Scalars)

				// 重定向错误包装类型
				if wrappers[methodCopy.ErrorTypeBase] {
					oldBase := methodCopy.ErrorTypeBase
					methodCopy.ErrorTypeBase = oldBase + "Error"
					methodCopy.ErrorType = strings.ReplaceAll(methodCopy.ErrorType, oldBase, oldBase+"Error")
				}

				// 根据接口入参协议精准自动适配参数字段命名风格
				reqCase := getContentTypeCase(ctx.Config, method.RequestContentType, method.ContentType)
				methodCopy.Args = make([]ArgumentInfo, len(method.Args))
				for l, arg := range method.Args {
					argCopy := arg
					if arg.Alias != "" {
						argCopy.Name = arg.Alias
					} else {
						argCopy.Name = formatTagName(arg.Name, reqCase)
					}
					argCopy.Type = cleanDocType(arg.Type, arg.Type, ctx.Scalars)
					methodCopy.Args[l] = argCopy
				}
				groupCopy.Endpoints[k] = methodCopy
			}
			modCopy.Groups[j] = groupCopy
		}
		docCtx.Modules[i] = modCopy
	}

	// 1. 生成 OpenAPI 3.0.3 标准格式的 api.json
	openApiDoc := ConvertToOpenAPI3(&docCtx)
	docData, err := json.MarshalIndent(openApiDoc, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 API 文档 JSON 失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(docsDir, "api.json"), docData, 0644); err != nil {
		return fmt.Errorf("写入 api.json 文件失败: %v", err)
	}

	// 2. 生成 api.html
	t, err := template.New("apihtml").Parse(apiHtmlTmpl)
	if err != nil {
		return fmt.Errorf("解析交互式文档 api.html 模板失败: %v", err)
	}
	var htmlBuf bytes.Buffer
	if err := t.Execute(&htmlBuf, struct{ ApiJson string }{string(docData)}); err != nil {
		return fmt.Errorf("渲染交互式文档 api.html 失败: %v", err)
	}
	return os.WriteFile(filepath.Join(docsDir, "api.html"), htmlBuf.Bytes(), 0644)
}
