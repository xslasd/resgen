package parser

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alecthomas/participle/v2"
	"github.com/alecthomas/participle/v2/lexer"
)

// ParseSchema 智能解析：支持多个文件或目录，合并所有声明后进行校验
func ParseSchema(paths ...string) (*Schema, error) {
	var files []string
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}

		if info.IsDir() {
			err := filepath.Walk(path, func(p string, info os.FileInfo, err error) error {
				if err == nil && !info.IsDir() && filepath.Ext(p) == ".res" {
					files = append(files, p)
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
		} else {
			files = append(files, path)
		}
	}

	globalSchema := &Schema{Declarations: make([]Declaration, 0)}

	for _, file := range files {
		fmt.Printf("Parsing schema file: %s\n", file)

		// 1. 预处理：提取注释
		comments, codeLines, err := collectComments(file)
		if err != nil {
			return nil, err
		}

		// 2. 解析 AST
		schema, err := ParseFile(file)
		if err != nil {
			return nil, err
		}

		// 3. 将注释挂载到 AST 节点
		attachCommentsToSchema(schema, comments, codeLines)

		globalSchema.Declarations = append(globalSchema.Declarations, schema.Declarations...)
	}

	if err := globalSchema.Validate(); err != nil {
		return nil, err
	}

	return globalSchema, nil
}

func collectComments(filename string) (map[int]string, map[int]bool, error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()

	comments := make(map[int]string)
	codeLines := make(map[int]bool)
	scanner := bufio.NewScanner(file)
	lineNum := 1
	for scanner.Scan() {
		line := scanner.Text()
		code, comment, hasComment := splitLineComment(line)
		trimmedCode := strings.TrimSpace(code)
		if hasComment {
			comments[lineNum] = comment
		}
		if trimmedCode != "" {
			codeLines[lineNum] = true
		}
		lineNum++
	}
	return comments, codeLines, scanner.Err()
}

func attachCommentsToSchema(s *Schema, comments map[int]string, codeLines map[int]bool) {
	for i := range s.Declarations {
		decl := &s.Declarations[i]
		line := decl.Pos.Line

		// 寻找节点上方的连续单行注释
		docLines := collectMultilineCommentsAbove(line, comments, codeLines)
		doc := strings.Join(docLines, "\n")
		if doc == "" {
			if txt, ok := comments[line]; ok {
				doc = txt
			}
		}

		if decl.Module != nil {
			decl.Module.Doc = doc
		}
		if decl.Scalar != nil {
			decl.Scalar.Doc = doc
		}
		if decl.Union != nil {
			decl.Union.Doc = doc
		}
		if decl.Enum != nil {
			decl.Enum.Doc = doc
			for j := range decl.Enum.Cases {
				c := &decl.Enum.Cases[j]
				cLines := collectMultilineCommentsAbove(c.Pos.Line, comments, codeLines)
				if len(cLines) > 0 {
					c.Doc = strings.Join(cLines, "\n")
				}
				if txt, ok := comments[c.Pos.Line]; ok {
					c.TrailingDoc = txt
				}
			}
		}
		if decl.Decorator != nil {
			decl.Decorator.Doc = doc
			if txt, ok := comments[decl.Decorator.Pos.Line]; ok {
				decl.Decorator.TrailingDoc = txt
			}
		}
		if decl.Model != nil {
			decl.Model.Doc = doc
			// 递归处理子字段
			for j := range decl.Model.Properties {
				p := &decl.Model.Properties[j]
				pLines := collectMultilineCommentsAbove(p.Pos.Line, comments, codeLines)
				if len(pLines) > 0 {
					p.Doc = strings.Join(pLines, "\n")
				}
				if txt, ok := comments[p.Pos.Line]; ok {
					p.TrailingDoc = txt
				}
			}
		}
		if decl.Group != nil {
			decl.Group.Doc = doc
			for j := range decl.Group.Endpoints {
				ep := &decl.Group.Endpoints[j]

				// 考虑修饰器可能在 endpoint 关键字上方的情况
				startLine := ep.Pos.Line
				if len(ep.Directives) > 0 && ep.Directives[0].Pos.Line < startLine {
					startLine = ep.Directives[0].Pos.Line
				}

				// 收集 Endpoint 上方的所有连续单行注释
				epLines := collectMultilineCommentsAbove(startLine, comments, codeLines)
				epDoc, paramDocs := parseComments(epLines)

				ep.Doc = epDoc
				if txt, ok := comments[ep.Pos.Line]; ok {
					ep.TrailingDoc = txt
				}

				for k := range ep.Args {
					a := &ep.Args[k]
					// 优先使用智能注释提取的专属描述
					if pd, ok := paramDocs[a.Name]; ok {
						a.Doc = pd
					} else if a.Pos.Line > ep.Pos.Line {
						aLines := collectMultilineCommentsAbove(a.Pos.Line, comments, codeLines)
						if len(aLines) > 0 {
							a.Doc = strings.Join(aLines, "\n")
						}
						if txt, ok := comments[a.Pos.Line]; ok {
							a.Doc = txt
						}
					}
				}
			}
		}
	}
}

// collectMultilineCommentsAbove 向上搜寻并收集某一位置上方的所有连续单行注释行（保持自上而下的正确顺序）
func collectMultilineCommentsAbove(line int, comments map[int]string, codeLines map[int]bool) []string {
	var lines []string
	for l := line - 1; l > 0; l-- {
		if codeLines[l] {
			break
		}
		if txt, ok := comments[l]; ok {
			lines = append([]string{txt}, lines...)
		}
	}
	return lines
}

// parseComments 智能解析连续注释块，提取参数文档并过滤主文档描述
func parseComments(lines []string) (string, map[string]string) {
	var mainDoc []string
	paramDocs := make(map[string]string)

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		found := false

		// 1. 尝试使用 ':' 或 '-' 切分（如 'id: ArticleID' 或 'id - ArticleID'）
		if idx := strings.IndexAny(trimmed, ":-"); idx > 0 {
			key := strings.TrimSpace(trimmed[:idx])
			val := strings.TrimSpace(trimmed[idx+1:])
			if isValidIdentifier(key) && val != "" {
				paramDocs[key] = val
				found = true
			}
		}

		// 2. 尝试使用两个或以上的空格或制表符切分（如 'id  ArticleID'）
		if !found {
			if idx := strings.Index(trimmed, "  "); idx > 0 {
				key := strings.TrimSpace(trimmed[:idx])
				val := strings.TrimSpace(trimmed[idx:])
				if isValidIdentifier(key) && val != "" {
					paramDocs[key] = strings.TrimSpace(val)
					found = true
				}
			} else if idx := strings.Index(trimmed, "\t"); idx > 0 {
				key := strings.TrimSpace(trimmed[:idx])
				val := strings.TrimSpace(trimmed[idx:])
				if isValidIdentifier(key) && val != "" {
					paramDocs[key] = strings.TrimSpace(val)
					found = true
				}
			}
		}

		// 如果都不属于任何参数描述，则为 Endpoint 的主说明文案
		if !found {
			mainDoc = append(mainDoc, line)
		}
	}

	return strings.Join(mainDoc, "\n"), paramDocs
}

// isValidIdentifier 校验是否是一个合法的 DSL 标识符
func isValidIdentifier(s string) bool {
	if len(s) == 0 {
		return false
	}
	first := s[0]
	if !((first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z') || first == '_') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func findImmediateComment(line int, comments map[int]string, codeLines map[int]bool) string {
	if codeLines[line-1] {
		return ""
	}
	if txt, ok := comments[line-1]; ok {
		return txt
	}
	return ""
}

// Validate 执行全局唯一性校验：模型重名、路由冲突、以及引用完整性校验
func (s *Schema) Validate() error {
	models := make(map[string]bool)
	modelDecls := make(map[string]*ModelDecl)
	modules := make(map[string]bool)
	decorators := make(map[string]bool)
	routes := make(map[string]string)

	// 预置基础类型
	baseTypes := map[string]bool{
		"String": true, "Int": true, "Float": true, "Boolean": true,
		"Time": true, "File": true, "Any": true, "Field": true,
	}

	// 第一遍：收集所有定义的名称
	for _, decl := range s.Declarations {
		if decl.Module != nil {
			// 允许同名 module 跨文件定义，以支持拆分大 DSL 文件
			modules[decl.Module.Name] = true
		}
		if decl.Model != nil {
			if models[decl.Model.Name] {
				return fmt.Errorf("%s: duplicate model defined: %s", decl.Model.Pos, decl.Model.Name)
			}
			models[decl.Model.Name] = true
			modelDecls[decl.Model.Name] = decl.Model
		}
		if decl.Decorator != nil {
			if decorators[decl.Decorator.Name] {
				return fmt.Errorf("%s: duplicate decorator/validator defined: %s", decl.Decorator.Pos, decl.Decorator.Name)
			}
			decorators[decl.Decorator.Name] = true
		}
		if decl.Scalar != nil {
			if models[decl.Scalar.Name] {
				return fmt.Errorf("%s: duplicate scalar defined: %s", decl.Scalar.Pos, decl.Scalar.Name)
			}
			models[decl.Scalar.Name] = true
		}
		if decl.Union != nil {
			if models[decl.Union.Name] {
				return fmt.Errorf("%s: duplicate union defined: %s", decl.Union.Pos, decl.Union.Name)
			}
			models[decl.Union.Name] = true
		}
		if decl.Enum != nil {
			if models[decl.Enum.Name] {
				return fmt.Errorf("%s: duplicate enum defined: %s", decl.Enum.Pos, decl.Enum.Name)
			}
			models[decl.Enum.Name] = true
		}
	}

	validateSealMeta := func(metaList []MetaEntry) error {
		for _, meta := range metaList {
			if meta.Key == "seal" {
				envName := ""
				var typeArgs []TypeRef
				if meta.Value.Generic != nil {
					envName = meta.Value.Generic.Name
					typeArgs = meta.Value.Generic.Args
				} else if meta.Value.Str != nil {
					envName = *meta.Value.Str
				}
				if envName == "" {
					return fmt.Errorf("%s: seal 元数据值为空", meta.Pos)
				}
				envDecl, ok := modelDecls[envName]
				if !ok {
					return fmt.Errorf("%s: seal 指向了未定义的模型 '%s'", meta.Pos, envName)
				}
				if len(typeArgs) > 0 {
					if len(typeArgs) != len(envDecl.TypeParams) {
						return fmt.Errorf("%s: 信封 '%s' 声明了 %d 个类型参数，但 seal 提供了 %d 个实参", meta.Pos, envName, len(envDecl.TypeParams), len(typeArgs))
					}
					for _, targ := range typeArgs {
						if err := validateTypeRef(targ, models, baseTypes, nil); err != nil {
							return fmt.Errorf("%s: seal 信封 '%s' 的泛型实参校验失败: %v", meta.Pos, envName, err)
						}
					}
				}
			}
		}
		return nil
	}

	// 第二遍：验证引用完整性
	for _, decl := range s.Declarations {
		if decl.Model != nil {
			// 收集泛型参数
			localTypes := make(map[string]bool)
			for _, tp := range decl.Model.TypeParams {
				localTypes[tp] = true
			}

			for _, prop := range decl.Model.Properties {
				if err := validateTypeRef(prop.Type, models, baseTypes, localTypes); err != nil {
					return fmt.Errorf("%s: model %s property %s: %v", prop.Pos, decl.Model.Name, prop.Name, err)
				}
			}
		}
		if decl.Union != nil {
			for _, c := range decl.Union.Cases {
				if c.Type != "Any" && !baseTypes[c.Type] && !models[c.Type] {
					return fmt.Errorf("%s: union %s case %s references undefined type: %s", c.Pos, decl.Union.Name, c.Key, c.Type)
				}
			}
		}
		if decl.Group != nil {
			for _, ep := range decl.Group.Endpoints {
				// 路由冲突校验
				fullPath := decl.Group.Path + ep.Path
				routeKey := fmt.Sprintf("%s %s", strings.ToUpper(ep.Method), fullPath)
				if existing, ok := routes[routeKey]; ok {
					return fmt.Errorf("%s: route conflict: %s is defined by both %s and %s", ep.Pos, routeKey, existing, ep.Name)
				}
				routes[routeKey] = ep.Name

				// 返回类型校验
				if ep.ReturnType != nil {
					if err := validateTypeRef(*ep.ReturnType, models, baseTypes, nil); err != nil {
						return fmt.Errorf("%s: endpoint %s: return type %v", ep.Pos, ep.Name, err)
					}
				}

				// 参数类型校验
				for _, arg := range ep.Args {
					if err := validateTypeRef(arg.Type, models, baseTypes, nil); err != nil {
						return fmt.Errorf("%s: endpoint %s: arg %s %v", arg.Pos, ep.Name, arg.Name, err)
					}
				}

				if err := validateSealMeta(ep.RequestMeta); err != nil {
					return err
				}
				if err := validateSealMeta(ep.ResponseMeta); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Schema) String() string {
	return fmt.Sprintf("Schema with %d declarations", len(s.Declarations))
}

func validateTypeRef(t TypeRef, models, baseTypes, localTypes map[string]bool) error {
	if t.IsArray != t.ArrEnd {
		return fmt.Errorf("语法错误: 数组类型的 '[' 和 ']' 必须成对出现")
	}
	if !t.IsArray && t.ArrNotNull {
		return fmt.Errorf("语法错误: 非数组类型 '%s' 不允许使用双叹号(如 %s!!)", t.Name, t.Name)
	}

	name := t.Name
	if !baseTypes[name] && !models[name] && (localTypes == nil || !localTypes[name]) {
		return fmt.Errorf("undefined type: %s", name)
	}
	for _, arg := range t.TypeArgs {
		if err := validateTypeRef(arg, models, baseTypes, localTypes); err != nil {
			return err
		}
	}
	return nil
}

var (
	resgenLexer = lexer.MustSimple([]lexer.SimpleRule{
		{Name: "Comment", Pattern: `#[^\n]*`},
		{Name: "Whitespace", Pattern: `\s+`},
		{Name: "RoutePath", Pattern: `/[a-zA-Z0-9_\-\/:]*`},
		{Name: "String", Pattern: `"(?:\\.|[^"])*"`},
		{Name: "Ident", Pattern: `[a-zA-Z_][a-zA-Z0-9_\.]*`},
		{Name: "Float", Pattern: `[-+]?\d*\.\d+`},
		{Name: "Int", Pattern: `[-+]?\d+`},
		{Name: "Arrow", Pattern: `=>`},
		{Name: "Punct", Pattern: `[-[!@#$%^&*()+_={}\|:;"'<,>.?/]|]`},
		{Name: "Invalid", Pattern: `.`},
	})

	Parser = participle.MustBuild[Schema](
		participle.Lexer(resgenLexer),
		participle.Elide("Whitespace", "Comment"),
		participle.Unquote("String"),
		participle.UseLookahead(5),
	)
)

// ParseFile 读取给定的 resgen 源文件并转换为 AST 树
func ParseFile(filename string) (*Schema, error) {
	bytes, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	return ParseFileContent(filename, string(bytes))
}

// ParseFileContent 从内存中的字符串内容解析 Schema，并且把注释关联上去
func ParseFileContent(filename, content string) (*Schema, error) {
	comments, codeLines, err := collectCommentsFromString(content)
	if err != nil {
		return nil, err
	}
	schema, err := Parser.ParseString(filename, content)
	if err != nil {
		return nil, enhanceParseError(filename, content, err)
	}
	attachCommentsToSchema(schema, comments, codeLines)
	return schema, nil
}

func collectCommentsFromString(content string) (map[int]string, map[int]bool, error) {
	comments := make(map[int]string)
	codeLines := make(map[int]bool)
	scanner := bufio.NewScanner(strings.NewReader(content))
	lineNum := 1
	for scanner.Scan() {
		line := scanner.Text()
		code, comment, hasComment := splitLineComment(line)
		trimmedCode := strings.TrimSpace(code)
		if hasComment {
			comments[lineNum] = comment
		}
		if trimmedCode != "" {
			codeLines[lineNum] = true
		}
		lineNum++
	}
	return comments, codeLines, scanner.Err()
}

// splitLineComment 分离一行中的代码与尾部注释，忽略双引号字符串中的 '#'
func splitLineComment(line string) (code string, comment string, hasComment bool) {
	inString := false
	escape := false
	for i := 0; i < len(line); i++ {
		char := line[i]
		if escape {
			escape = false
			continue
		}
		if char == '\\' {
			escape = true
			continue
		}
		if char == '"' {
			inString = !inString
			continue
		}
		if char == '#' && !inString {
			return line[:i], strings.TrimSpace(line[i+1:]), true
		}
	}
	return line, "", false
}
