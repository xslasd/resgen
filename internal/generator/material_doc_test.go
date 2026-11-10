package generator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xslasd/resgen/internal/config"
	"github.com/xslasd/resgen/internal/parser"
)

func TestImportMaterialSingleDocGen(t *testing.T) {
	schemaContent := `
module MaterialMod

input RawMaterialBasicInfoInput {
	name: String!
	code: String!
}

input SomeParentInput {
	items: [RawMaterialBasicInfoInput!]!
	names: [String!]!
}

type MaterialImportResult {
	id: Int!
	success: Boolean!
}

group MaterialGroup /import/material {
	POST /single => ImportMaterialSingle(data: [RawMaterialBasicInfoInput!]!, formula_gid: String, isMappingMode: Boolean!): [MaterialImportResult!]!
	POST /parent => ImportParent(input: SomeParentInput!): Boolean!
}
`
	schema, err := parser.Parser.ParseString("material.res", schemaContent)
	if err != nil {
		t.Fatalf("ParseString failed: %v", err)
	}

	conf := &config.Config{
		Generator: config.GeneratorConfig{
			Package:       "material",
			EnableApiDocs: true,
			DefaultCase:   "snake",
		},
	}

	tmpDir, err := os.MkdirTemp("", "resgen_material_doc_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	if err := Generate(schema, tmpDir, conf); err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	apiJsonBytes, err := os.ReadFile(filepath.Join(tmpDir, "docs", "api.json"))
	if err != nil {
		t.Fatalf("failed to read api.json: %v", err)
	}

	var doc OpenAPIDocument
	if err := json.Unmarshal(apiJsonBytes, &doc); err != nil {
		t.Fatalf("Unmarshal api.json failed: %v", err)
	}

	// 1. 验证 ImportMaterialSingleArgs.data 是否正确生成为数组类型且指向 RawMaterialBasicInfoInput，并保留 DSL 完整表达式
	singleArgsSchema := doc.Components.Schemas["ImportMaterialSingleArgs"]
	if singleArgsSchema == nil {
		t.Fatalf("ImportMaterialSingleArgs schema not found")
	}

	dataProp := singleArgsSchema.Properties["data"]
	if dataProp == nil {
		t.Fatalf("ImportMaterialSingleArgs.data property not found")
	}
	if dataProp.Type != "array" {
		t.Errorf("ImportMaterialSingleArgs.data type = %q, want 'array'", dataProp.Type)
	}
	if dataProp.Items == nil || dataProp.Items.Ref != "#/components/schemas/RawMaterialBasicInfoInput" {
		t.Errorf("ImportMaterialSingleArgs.data items ref = %v, want '#/components/schemas/RawMaterialBasicInfoInput'", dataProp.Items)
	}
	if dataProp.ResTypeDSL != "[RawMaterialBasicInfoInput!]!" {
		t.Errorf("ImportMaterialSingleArgs.data ResTypeDSL = %q, want '[RawMaterialBasicInfoInput!]!'", dataProp.ResTypeDSL)
	}

	// 2. 验证 SomeParentInput 内部数组模型与数组基础类型
	parentSchema := doc.Components.Schemas["SomeParentInput"]
	if parentSchema == nil {
		t.Fatalf("SomeParentInput schema not found")
	}
	itemsProp := parentSchema.Properties["items"]
	if itemsProp == nil || itemsProp.Type != "array" || itemsProp.Items == nil || itemsProp.Items.Ref != "#/components/schemas/RawMaterialBasicInfoInput" {
		t.Errorf("SomeParentInput.items schema mismatch: %+v", itemsProp)
	}
	if itemsProp.ResTypeDSL != "[RawMaterialBasicInfoInput!]!" {
		t.Errorf("SomeParentInput.items ResTypeDSL = %q, want '[RawMaterialBasicInfoInput!]!'", itemsProp.ResTypeDSL)
	}
	namesProp := parentSchema.Properties["names"]
	if namesProp == nil || namesProp.Type != "array" || namesProp.Items == nil || namesProp.Items.Type != "string" {
		t.Errorf("SomeParentInput.names schema mismatch: %+v", namesProp)
	}
	if namesProp.ResTypeDSL != "[String!]!" {
		t.Errorf("SomeParentInput.names ResTypeDSL = %q, want '[String!]!'", namesProp.ResTypeDSL)
	}

	// 3. 验证 api.html 正确生成并包含 resolveSchemaType
	apiHtmlBytes, err := os.ReadFile(filepath.Join(tmpDir, "docs", "api.html"))
	if err != nil {
		t.Fatalf("failed to read api.html: %v", err)
	}
	apiHtml := string(apiHtmlBytes)
	if !strings.Contains(apiHtml, "resolveSchemaType") {
		t.Errorf("api.html should contain resolveSchemaType")
	}

	// 4. 验证接口返回值 DSL 是否完整包含感叹号 [MaterialImportResult!]!
	singleOp := doc.Paths["/import/material/single"]["post"]
	if singleOp.ReturnTypeDSL != "[MaterialImportResult!]!" {
		t.Errorf("singleOp.ReturnTypeDSL = %q, want '[MaterialImportResult!]!'", singleOp.ReturnTypeDSL)
	}
	if singleOp.ReturnType != "[MaterialImportResult!]!" {
		t.Errorf("singleOp.ReturnType = %q, want '[MaterialImportResult!]!'", singleOp.ReturnType)
	}
}
