# 本地 Agent 测试 Portal

用 Portal 编辑 Agent 的提示词、输入输出字段、共享 Skill 和工具样例，再用同一份配置试聊。编辑只需要本地文件，发送消息时才会调用模型。

## 启动

在仓库根目录运行以下命令。所需的 Go 版本见 [go.mod](../go.mod)。

```sh
go run ./cmd/agentportal
```

保持终端运行，结束时按 `Ctrl+C`。默认地址是 [http://127.0.0.1:8081](http://127.0.0.1:8081)。默认读写 `internal/agent/`，可在启动命令后加 `-agent-dir "资产目录路径"` 指向另一份完整的 Agent 资产，或加 `-port 8082` 更换端口。

发送试聊消息需要在启动前设置 `LLM_API_KEY`。也可以将仓库根目录的 `.env.local.example` 复制为 `.env.local`，填入密钥，按需设置 `LLM_BASE_URL` 和 `LLM_MODEL`。已有本地配置时直接编辑该文件，然后在 Bash 或 Zsh 中启动或重启 Portal。[配置模板](../.env.local.example)

```sh
. ./.env.local
go run ./cmd/agentportal
```

## 一个 Agent 怎样运行

| 位置 | 作用 |
| --- | --- |
| `scenes/<id>/agent.json` | 一份文件定义一个 Agent。这里声明输入 `input`、输出 `output`、启用的 Skill 和工具，也可指定模型和调用上限。 |
| `system_prompt` 指向的文件 | 通常是同目录的 `system.md`，用来写角色、判断规则和回答要求。运行时把它和公共模板 `infra.md`、本次启用的能力及输入输出要求拼成最终提示词。 |
| `skills/` 与工具注册表 | 所有 Agent 共用。模型看到已启用 Skill 的说明，通过 `read_skill` 读取正文。业务工具在 Go 中注册，Portal 按入参匹配已保存的样例。 |

每轮开始时先校验输入，模型返回后再校验输出。对象的字段名、类型、必填和取值范围都写在契约里。比如估值金额允许为 `0`，但模型漏回这个必填字段时，Portal 会指出具体字段，本轮不会进入会话历史。

登录要求取决于启用的能力。估值只读取调用方提交的标签，可匿名运行。启用了 `get_self_profile` 等个人数据工具的 Agent 则需要当前用户，由模型在需要时调用工具获取最新资料快照；在 Portal 中可像其他内置工具一样维护和切换工具样例。`get_current_time` 默认取 Portal 启动时刻，也可选用时间样例。

## 编辑和试聊

1. **新建或调整 Agent**。点「Agent」旁的 ＋，填写 ID 和提示词。ID 以小写字母开头，用小写字母、数字和单个连字符分词，创建后固定。已有 Agent 可从左侧选中。
2. **定义输入和输出**。打开「Agent 设置」里的「输入契约」和「输出契约」。自由对话选「文本」。需要业务字段时选「对象」，逐项填写字段名、类型、是否必填，可展开「说明与约束」补充中文名称、说明、单位、范围及文本可选值（`enum`）。字段支持文本、整数、数值、布尔、列表和嵌套对象。选好 Skill 和工具后点「创建 Agent」或「保存设置」。已有 Agent 的提示词可单独保存。
3. **管理 Skill 和工具**。Skill 的「说明」写何时读取，正文写规则或步骤，删除前先在引用它的 Agent 中取消勾选。已实现的工具可维护样例，每条记录一次调用的入参和 JSON 返回值。新工具可建为提案，在「试聊配置」中启用，开发者实现并注册后即可在「Agent 设置」中选择。
4. **试聊**。选好提案和工具样例后点「用草稿试聊」。自由文本直接输入。顶层文本配置了 `enum` 时，从下拉框选择本轮消息。对象输入按表单填写。会话固定开聊时的提示词、字段、Skill 和样例，测试新改动要点「用草稿新开对话」。展开「查看本次完整 system」和回答下的步骤，可核对模型请求、工具入参和结果、命中样例、用量及耗时。

客服默认沿用对话历史。估值在「Agent 设置」中启用了「每次独立运行」。修改标签后直接点「独立运行」，模型只收到本次标签，页面保留历次报价供对比。修改这个设置后，新开试聊即可生效。

试聊可以使用未保存的草稿，创建和保存按钮才会写入项目。如果其他编辑器或标签页已改动文件，Portal 会保留草稿并提示冲突。先复制需要保留的改动，再重读项目版本合并。

## 调试完成后提交给开发者

先保存所有相关资源，确认「草稿」标记消失，开一个新对话复测。以下路径均相对仓库的 `internal/agent/`，按本次实际改动选择新增、修改或删除的文件。在仓库外使用 `-agent-dir` 时，先按相同路径将改动带回 Git 工作副本。

| 改动 | 要提交的文件 |
| --- | --- |
| Agent 定义与提示词 | `scenes/<id>/agent.json` 和其中 `system_prompt` 指向的文件 |
| Go 调用方法 | 新增、删除 Agent 或改动输入输出契约时，由开发者重新生成并提交 `bindings_gen.go` |
| 共享 Skill | `skills/<Skill ID>/SKILL.md` |
| 已实现工具的样例 | `portal/fixtures/<工具名>.json` |
| 提案工具的定义和样例 | `portal/proposed-tools/<工具名>.json` |

可以用图形化 Git 客户端建分支、勾选文件、提交并推送。使用终端时，在仓库根目录执行，把尖括号里的内容换成实际值。有多项文件改动时逐项运行 `git add`。

```sh
git switch -c "<分支名>"
git status --short
git add -- "<相对仓库根目录的变更文件路径>"
git diff --cached --name-status
```

核对暂存清单后，提交并推送当前分支。

```sh
git commit -m "<本次改动的说明>"
git push -u origin HEAD
```

在仓库网页发起合并请求（PR），写明 Agent ID、希望接入的产品位置、一条可复现的输入和预期结果。用到工具提案时附上名称、选中的样例和需要实现的行为。没有仓库提交权限时，可按相同目录结构打包 ZIP，附上起始版本和删除或改名的路径，由开发者合入 Git。

## 开发者接入 Go 服务

在仓库根目录运行以下命令。生成器扫描项目内的 Agent 定义，更新 Go 调用方法。全量测试会检查生成文件与项目定义是否一致。只改提示词或 Skill 时可以直接运行测试。[生成的 Go 方法](../internal/agent/bindings_gen.go)

```sh
go generate ./internal/agent
go test -mod=readonly ./...
```

在服务入口用 `agent.LoadCatalog(agent.NewRegistry(profiles, time.Now))` 加载内嵌定义。加载成功后将 `agent.NewRuntime(catalog, llmClient)` 注入业务服务。生成器根据 ID 把 `hourly-valuation` 转成 `HourlyValuation` 方法，并生成输入和返回类型。估值调用可以使用匿名身份。

```go
client := runtime.ForActor(agent.Actor{})
quote, err := client.HourlyValuation(ctx, agent.HourlyValuationInput{Tags: tags})
```

`tags` 是完整的 `[]string`，空列表传 `[]string{}`。调用成功后读取 `quote.SuggestedHourlyRateCents` 和 `quote.Explanation`。使用当前用户能力时传 `agent.Actor{UserID: userID}`。每次类型化调用独立执行，支持通过 `ctx` 取消。多轮 Agent 可用 `Runtime.Run` 传入之前成功轮次的历史。配置 `single_turn: true` 后，运行时每次都从本轮开始。按 ID 发现能力可以使用 `Catalog.IDs()`、`Catalog.Definition(id)` 和 `Catalog.AllowsAnonymous(id)`。

输入和输出使用项目支持的 JSON Schema 子集。顶层为 `string` 或 `object`。所有字段可设置中文名称（`title`）与说明（`description`）；对象支持 `properties`、`required` 和布尔值 `additionalProperties`，列表通过 `items` 指定元素类型，文本支持 `enum` 可选值列表。可限制文本长度、列表长度和数值范围。默认新建的对象只接受已声明字段，生成 Go 结构体，整数映射为 `int64`，可选字段用指针表示。允许额外字段的对象生成 `map[string]json.RawMessage`。
