package parser

import (
	"strings"
	"testing"
)

func TestEnhanceParseError_NestedInputInsideType(t *testing.T) {
	// 用户在模型内部写了 input LoginInput
	src := `module AuthMod

type PrevModel {
    id: Int!
    input LoginInput {
        login_id: String!
        password: String!
    }
}
`
	_, err := ParseFileContent("test.res", src)
	if err == nil {
		t.Fatalf("expected parse error, got nil")
	}
	errMsg := err.Error()
	t.Logf("Enhanced Error Msg:\n%s", errMsg)

	if !strings.Contains(errMsg, "不能嵌套在其他结构体") && !strings.Contains(errMsg, "缺少闭合大括号 '}'") {
		t.Errorf("expected diagnostic message, got: %s", errMsg)
	}
}

func TestEnhanceParseError_UnclosedBraceDirectlyFollowedByInput(t *testing.T) {
	// 上方模型未闭合大括号，直接跟着顶层声明 input LoginInput
	src := `module AuthMod

type PrevModel {
    id: Int!

input LoginInput {
    login_id: String!
    password: String!
}
`
	_, err := ParseFileContent("test.res", src)
	if err == nil {
		t.Fatalf("expected parse error, got nil")
	}
	errMsg := err.Error()
	t.Logf("Enhanced Error Msg:\n%s", errMsg)

	if !strings.Contains(errMsg, "缺少闭合大括号 '}'") {
		t.Errorf("expected error message to mention missing '}', got: %s", errMsg)
	}
	if !strings.Contains(errMsg, "第 3 行") {
		t.Errorf("expected error message to point to unclosed line 3, got: %s", errMsg)
	}
}

func TestEnhanceParseError_UnclosedBraceBeforeInput(t *testing.T) {
	// 场景 1: 上方模型未闭合大括号，导致顶层 input LoginInput 报错
	src := `module AuthMod

type PrevModel {
    id: Int!
    # 登录接口
    POST /login => Login(input: LoginInput): LoginOutput

input LoginInput {
    login_id: String!
    password: String!
}
`
	_, err := ParseFileContent("test.res", src)
	if err == nil {
		t.Fatalf("expected parse error, got nil")
	}
	errMsg := err.Error()
	t.Logf("Enhanced Error Msg:\n%s", errMsg)

	if !strings.Contains(errMsg, "缺少闭合大括号 '}'") {
		t.Errorf("expected error message to mention missing '}', got: %s", errMsg)
	}
	if !strings.Contains(errMsg, "第 3 行") {
		t.Errorf("expected error message to point to unclosed line 3, got: %s", errMsg)
	}
}

func TestEnhanceParseError_MissingColon(t *testing.T) {
	// 场景 2: 字段名和类型之间缺少冒号
	src := `module AuthMod

input SomeInput {
    login LoginInput
}
`
	_, err := ParseFileContent("test.res", src)
	if err == nil {
		t.Fatalf("expected parse error, got nil")
	}
	errMsg := err.Error()
	t.Logf("Enhanced Error Msg:\n%s", errMsg)

	if !strings.Contains(errMsg, "缺少冒号 ':'") {
		t.Errorf("expected error message to mention missing ':', got: %s", errMsg)
	}
	if !strings.Contains(errMsg, "login: LoginInput") {
		t.Errorf("expected error message to suggest 'login: LoginInput', got: %s", errMsg)
	}
}

func TestEnhanceParseError_BareMethodAtTopLevel(t *testing.T) {
	// 场景 3: 接口端点裸写在顶层，没有 group
	src := `module AuthMod

# 登录接口
POST /login => Login(input: LoginInput): LoginOutput

input LoginInput {
    login_id: String!
    password: String!
}
`
	_, err := ParseFileContent("test.res", src)
	if err == nil {
		t.Fatalf("expected parse error, got nil")
	}
	errMsg := err.Error()
	t.Logf("Enhanced Error Msg:\n%s", errMsg)

	if !strings.Contains(errMsg, "不能直接声明在模块顶层") {
		t.Errorf("expected error message to mention cannot declare at top level, got: %s", errMsg)
	}
	if !strings.Contains(errMsg, "group") {
		t.Errorf("expected error message to mention group, got: %s", errMsg)
	}
}

func TestEnhanceParseError_InputInsideGroup(t *testing.T) {
	// 场景 4: input 嵌套在 group 内部
	src := `module AuthMod

group AuthGroup / {
    POST /login => Login(input: LoginInput): LoginOutput

    input LoginInput {
        login_id: String!
        password: String!
    }
}
`
	_, err := ParseFileContent("test.res", src)
	if err == nil {
		t.Fatalf("expected parse error, got nil")
	}
	errMsg := err.Error()
	t.Logf("Enhanced Error Msg:\n%s", errMsg)

	if !strings.Contains(errMsg, "不能嵌套在 group 接口分组块内部") {
		t.Errorf("expected error message to mention cannot nest inside group, got: %s", errMsg)
	}
}

func TestEnhanceParseError_FallbackNoDuplicatePos(t *testing.T) {
	// 场景 5: 触发兜底语法错误分支，确保不会重复拼接 "test.res:line:col:"
	src := `module AuthMod
unknown_top_keyword Foo {
    id: Int
}
`
	_, err := ParseFileContent("test.res", src)
	if err == nil {
		t.Fatalf("expected parse error, got nil")
	}
	errMsg := err.Error()
	t.Logf("Enhanced Error Msg:\n%s", errMsg)

	if strings.Count(errMsg, "test.res:") != 1 {
		t.Errorf("expected 'test.res:' to appear exactly once, got %d in: %s", strings.Count(errMsg, "test.res:"), errMsg)
	}
}

