package parser

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/alecthomas/participle/v2"
	"github.com/alecthomas/participle/v2/lexer"
)

var (
	topLevelKeywords = map[string]string{
		"input":     "输入模型",
		"type":      "输出模型",
		"wrap":      "包装器模型",
		"group":     "路由分组",
		"union":     "联合类型",
		"enum":      "枚举类型",
		"scalar":    "标量类型",
		"module":    "模块声明",
		"decorator": "装饰器声明",
		"validator": "验证器声明",
	}

	httpMethods = map[string]bool{
		"GET": true, "POST": true, "PUT": true, "DELETE": true, "PATCH": true,
		"get": true, "post": true, "put": true, "delete": true, "patch": true,
	}

	reUnexpectedToken = regexp.MustCompile(`unexpected token "([^"]+)"(?:\s*\((expected [^)]+)\))?`)
	rePosErr          = regexp.MustCompile(`^(?:.*?[/\\])?([^/\\]+):(\d+):(\d+):\s*(.*)$`)
)

type braceInfo struct {
	line int
	col  int
	text string
}

// scanBraces 扫描整个代码内容中未闭合的大括号
func scanBraces(content string, upToLine int) []braceInfo {
	var stack []braceInfo
	lines := strings.Split(content, "\n")
	limit := len(lines)
	if upToLine > 0 && upToLine < limit {
		limit = upToLine
	} else if upToLine == 0 {
		limit = 0
	}

	for lineIdx := 0; lineIdx < limit; lineIdx++ {
		line := lines[lineIdx]
		inString := false
		escape := false

		for colIdx := 0; colIdx < len(line); colIdx++ {
			char := line[colIdx]

			if escape {
				escape = false
				continue
			}
			if char == '\\' && inString {
				escape = true
				continue
			}
			if char == '"' {
				inString = !inString
				continue
			}
			if inString {
				continue
			}
			if char == '#' {
				break // 本行后续是注释，忽略
			}

			if char == '{' {
				stack = append(stack, braceInfo{
					line: lineIdx + 1,
					col:  colIdx + 1,
					text: strings.TrimSpace(line),
				})
			} else if char == '}' {
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
			}
		}
	}
	return stack
}

// enhanceParseError 对 Participle 原始的语法错误进行智能分析并转译为人性化的中文提示
func enhanceParseError(filename string, content string, origErr error) error {
	if origErr == nil {
		return nil
	}

	rawMsg := origErr.Error()
	errPos := lexer.Position{Filename: filename}

	var perr participle.Error
	if errors.As(origErr, &perr) {
		errPos = perr.Position()
		rawMsg = perr.Message()
	} else if m := rePosErr.FindStringSubmatch(rawMsg); len(m) == 5 {
		errPos.Filename = m[1]
		fmt.Sscanf(m[2], "%d", &errPos.Line)
		fmt.Sscanf(m[3], "%d", &errPos.Column)
		rawMsg = m[4]
	}

	lines := strings.Split(content, "\n")
	lineText := ""
	if errPos.Line > 0 && errPos.Line <= len(lines) {
		lineText = strings.TrimSpace(lines[errPos.Line-1])
	}

	// 计算严格在出错行之前的大括号堆栈
	scanLineLimit := errPos.Line - 1
	if scanLineLimit < 0 {
		scanLineLimit = 0
	}
	unclosedBraces := scanBraces(content, scanLineLimit)

	// 1. 匹配 unexpected token "<token>"
	if matches := reUnexpectedToken.FindStringSubmatch(rawMsg); len(matches) > 1 {
		badToken := matches[1]
		expectedPart := ""
		if len(matches) > 2 {
			expectedPart = matches[2]
		}

		// 场景 A: 在解析结构体字段时期望 ":"，但读到了标识符 (例如 unexpected token "LoginInput" (expected ":" TypeRef DirectiveUsage*))
		if strings.Contains(expectedPart, `":" TypeRef`) || strings.Contains(expectedPart, `":"`) {
			// 在当前出错行中查找 badToken 前面的标识符
			words := extractWordsBefore(lineText, badToken)
			if len(words) > 0 {
				prevWord := words[len(words)-1]

				// 检查前面的词是否是顶层关键字 (如 input, type, group 等)
				if kwDesc, isTopKw := topLevelKeywords[prevWord]; isTopKw {
					if len(unclosedBraces) > 0 {
						lastBrace := unclosedBraces[len(unclosedBraces)-1]
						return fmt.Errorf(
							"%s:%d:%d: 语法错误: 解析结构体字段时遇到了顶层%s关键字 '%s'\n"+
								"  💡 原因分析: 上方第 %d 行的 '%s' 缺少闭合大括号 '}'，导致后续的顶层声明 '%s %s' 被误解析为该结构体的内部字段。\n"+
								"  👉 修复建议: 请在第 %d 行上方添加闭合大括号 '}' 将上一模型闭合。",
							errPos.Filename, errPos.Line, errPos.Column, kwDesc, prevWord,
							lastBrace.line, lastBrace.text, prevWord, badToken,
							errPos.Line,
						)
					}
					return fmt.Errorf(
						"%s:%d:%d: 语法错误: 顶层%s声明 '%s %s' 不能嵌套在其他结构体或分组内部。\n"+
							"  👉 修复建议: 请确保各个模型与分组独立处于顶层，并检查各自的大括号是否完整闭合。",
						errPos.Filename, errPos.Line, errPos.Column, kwDesc, prevWord, badToken,
					)
				}

				// 普通字段名与类型之间缺少冒号 ':'
				return fmt.Errorf(
					"%s:%d:%d: 语法错误: 字段 '%s' 与其类型 '%s' 之间缺少冒号 ':'\n"+
						"  👉 修复建议: 请将 '%s %s' 修改为 '%s: %s'。",
					errPos.Filename, errPos.Line, errPos.Column, prevWord, badToken,
					prevWord, badToken, prevWord, badToken,
				)
			}
		}

		// 场景 B: 遇到了 HTTP 方法 (POST, GET 等)，但处于顶层或在结构体内部
		if httpMethods[strings.ToUpper(badToken)] {
			if len(unclosedBraces) > 0 {
				lastBrace := unclosedBraces[len(unclosedBraces)-1]
				return fmt.Errorf(
					"%s:%d:%d: 语法错误: 在模型内部遇到了接口定义 '%s'\n"+
						"  💡 原因分析: 上方第 %d 行的 '%s' 缺少闭合大括号 '}'，导致接口被误当成了模型内容。\n"+
						"  👉 修复建议: 请在接口上方补全闭合大括号 '}'。",
					errPos.Filename, errPos.Line, errPos.Column, lineText,
					lastBrace.line, lastBrace.text,
				)
			}
			return fmt.Errorf(
				"%s:%d:%d: 语法错误: 接口端点 '%s' 不能直接声明在模块顶层。\n"+
					"  👉 修复建议: 所有接口必须定义在 group 路由分组块内，例如:\n"+
					"      group AuthGroup /auth {\n"+
					"          %s\n"+
					"      }",
				errPos.Filename, errPos.Line, errPos.Column, lineText, lineText,
			)
		}

		// 场景 C: 在未闭合块内部遇到了 input / type 等顶层声明关键字
		if kwDesc, isTopKw := topLevelKeywords[badToken]; isTopKw {
			if len(unclosedBraces) > 0 {
				lastBrace := unclosedBraces[len(unclosedBraces)-1]
				trimmedBraceText := strings.TrimSpace(lastBrace.text)
				isGroup := strings.HasPrefix(trimmedBraceText, "group ") || strings.HasPrefix(trimmedBraceText, "group/")
				if !isGroup {
					return fmt.Errorf(
						"%s:%d:%d: 语法错误: 解析结构体时遇到了顶层%s关键字 '%s'\n"+
							"  💡 原因分析: 上方第 %d 行的 '%s' 缺少闭合大括号 '}'，导致后续的顶层声明 '%s' 发生语法错位。\n"+
							"  👉 修复建议: 请在第 %d 行上方补全闭合大括号 '}'。",
						errPos.Filename, errPos.Line, errPos.Column, kwDesc, badToken,
						lastBrace.line, lastBrace.text, badToken,
						errPos.Line,
					)
				}
			}
			return fmt.Errorf(
				"%s:%d:%d: 语法错误: %s '%s' 是顶层声明，不能嵌套在 group 接口分组块内部。\n"+
					"  👉 修复建议: 请将该%s移至 group 外部的模块顶层声明，并确保大括号各自独立闭合。",
				errPos.Filename, errPos.Line, errPos.Column, kwDesc, badToken, kwDesc,
			)
		}
	}

	// 场景 D: 文件结尾未闭合大括号
	if strings.Contains(rawMsg, "unexpected EOF") || strings.Contains(rawMsg, "<EOF>") {
		allUnclosed := scanBraces(content, len(lines))
		if len(allUnclosed) > 0 {
			last := allUnclosed[len(allUnclosed)-1]
			return fmt.Errorf(
				"%s:%d:%d: 语法错误: 文件末尾缺少闭合大括号 '}'。\n"+
					"  💡 未闭合的大括号位于第 %d 行: '%s'。",
				errPos.Filename, errPos.Line, errPos.Column,
				last.line, last.text,
			)
		}
	}

	// 场景 E: 兜底清理 - 将 Participle 内部语法节点名称人性化
	humanizedMsg := humanizeGrammarMessage(rawMsg)
	return fmt.Errorf("%s:%d:%d: 语法错误: %s", errPos.Filename, errPos.Line, errPos.Column, humanizedMsg)
}

// extractWordsBefore 提取行文本中指定 token 之前的所有标识符词汇
func extractWordsBefore(lineText, targetToken string) []string {
	idx := strings.Index(lineText, targetToken)
	if idx <= 0 {
		return nil
	}
	sub := lineText[:idx]
	reWord := regexp.MustCompile(`[a-zA-Z_][a-zA-Z0-9_\.]*`)
	return reWord.FindAllString(sub, -1)
}

// humanizeGrammarMessage 清洗 Participle 错误信息中的 AST 节点英文名
func humanizeGrammarMessage(msg string) string {
	replacements := []struct {
		target string
		repl   string
	}{
		{`expected ":" TypeRef DirectiveUsage*`, "缺少冒号 ':' 或类型声明"},
		{`expected "}"`, "缺少闭合大括号 '}'"},
		{`expected ")"`, "缺少闭合括号 ')'"},
		{`FieldDecl`, "字段声明"},
		{`EndpointDecl`, "接口声明"},
		{`DirectiveUsage`, "指令声明"},
		{`TypeRef`, "类型声明"},
		{`MetaEntry`, "元数据声明"},
	}

	res := msg
	for _, r := range replacements {
		res = strings.ReplaceAll(res, r.target, r.repl)
	}
	return res
}
