package server

import (
	"crypto/sha256"
	"fmt"
	"log"
	"strings"

	"github.com/Autumn-27/artex/agent"
)

// Pro-line reporter prompt / trigger message / tool description upgrade helpers,
// ported from huocai250/ARTEX-Pro (0.3.21). Kept in their own file so the BaaRai
// orchestration.go stays close to upstream.

const previousFindingReportToolDescription = "为已登记的漏洞一次写入/更新【详细报告】和【交付报告】(均为 Markdown,整段覆盖旧内容)。finding_id 传 report_finding 返回的那个 id(\"finding recorded: <id>\" 里的数字)。交付报告面向开发修复，按必要性和证据给出简洁、可复测的内容；保存时 ARTEX 会自动附加本漏洞全部已绑定 HTTP 流量的完整原始请求和响应，不要在正文重复粘贴这些报文。cvss_vector 提供完整 CVSS 4.0 Base 向量。"

const previousFindingReportToolDescriptionTemplateV1 = "为已登记的漏洞一次写入/更新【详细报告】和【交付报告】(Markdown 全文，整段覆盖)。finding_id 传 finding_node_id（report_finding 第一行的数字）。交付报告必须包含一级标题、漏洞名称和单行 CVSS 4.0 报告头，二级标题按顺序固定为：描述、修复、测试过程、攻击链路、证据说明；各节非空。描述内必须有三级标题“定级依据”；测试过程内必须有“发现过程与攻击思路”“失败尝试与未验证项”；证据说明内必须有“Burp 复现”“复测标准”。测试记录写清工具参数、判据和时间。缺少证据写“未验证”，不得补造；格式错误时按工具反馈补齐后重新保存。保存时 GO PRO 会在证据说明内成对附加全部已绑定 HTTP 请求和响应，正文指明对应证据编号与用途，不要重复抄写绑定报文。cvss_vector 提供完整 CVSS 4.0 Base 向量。"

const previousFindingReportToolDescriptionTemplateV2 = "为已登记的漏洞一次写入/更新【详细报告】和【交付报告】(Markdown 全文，整段覆盖)。finding_id 传 finding_node_id（report_finding 第一行的数字）。交付报告必须包含一个一级标题和一行 CVSS 4.0 信息。一级标题就是漏洞名称，不再另写“漏洞名称”字段；CVSS 向量、分数和等级只写一次。二级标题按顺序固定为：描述、修复、测试过程、攻击链路、证据说明；各节非空。描述内必须有三级标题“定级依据”；测试过程内必须有“发现过程与攻击思路”“失败尝试与未验证项”；证据说明内必须有“Burp 复现”“复测标准”。攻击链路必须包含 text 代码块树形图，写清起点和至少一条带内容的分支，并说明功能来源、接口或工具和实际结果。测试记录写清工具参数、判据和时间。缺少证据写“未验证”，不得补造；格式错误时按工具反馈补齐后重新保存。保存时 GO PRO 会在证据说明内成对附加全部已绑定 HTTP 请求和响应，正文指明对应证据编号与用途，不要重复抄写绑定报文。cvss_vector 提供完整 CVSS 4.0 Base 向量。"

const previousFindingReportToolDescriptionTemplateV3 = "为已登记的漏洞一次写入/更新【详细报告】和【交付报告】(Markdown 全文，整段覆盖)。finding_id 传 finding_node_id（report_finding 第一行的数字）。交付报告头只写一个漏洞名称和一行 CVSS 4.0 信息。二级标题必须逐字依次写为：漏洞描述、测试过程、攻击链路、修复建议、证据说明；不能缩写或换成近义标题。正文短句，优先写复现和修复；完整绑定报文由 GO PRO 自动附加，不要重抄。HTTP 测试过程写 Burp Repeater 的请求、账号会话、修改项、顺序和判据；并发测试先发基线查询，再将相同请求放入标签组选择 Send group in parallel，最后发回读查询；不编造线程控件。失败尝试和未验证边界简短说明，不得补造。保存时 GO PRO 会在证据说明内成对附加全部已绑定 HTTP 请求和响应。正文按材料用途称呼，不抄写内部证据 ID 或重复报文。cvss_vector 提供完整 CVSS 4.0 Base 向量。"

const previousFindingReportToolDescriptionTemplateV4 = "为已登记的漏洞一次写入/更新【详细报告】和【交付报告】(Markdown 全文，整段覆盖)。finding_id 传 finding_node_id（report_finding 第一行的数字）。交付报告须包含一个漏洞名称一级标题、一行 CVSS 4.0 信息，并按顺序使用二级标题：描述、修复、测试过程、攻击链路、证据说明。须包含三级标题“定级依据”“发现过程与攻击思路”“失败尝试与未验证项”“Burp 复现”“复测标准”。材料不足时在对应位置说明未验证或缺少什么。正文用具体操作、结果和修复办法说明问题。绑定的原始材料由 ARTEX 完整附加，不能改写或重复粘贴。HTTP 报告须提供 Burp Repeater 复现说明；实际未用 Burp 时要标明复测未验证。攻击链用 text 代码块展示有证据支持的步骤。CVSS 信息与风险等级只在报告头出现一次；不得使用“判决项”“阴性结果”“属主”“W07”等内部或实验记录词。保存时 GO PRO 会在证据说明内成对附加全部已绑定 HTTP 请求和响应。正文按材料用途称呼，不抄写内部证据 ID 或重复报文。cvss_vector 提供完整 CVSS 4.0 Base 向量。"

const previousDeliveryReportSaveGuidance = "交付报告须包含一个漏洞名称一级标题和一行 CVSS 4.0 信息，并按顺序使用二级标题：描述、修复、测试过程、攻击链路、证据说明。须包含三级标题“定级依据”“发现过程与攻击思路”“失败尝试与未验证项”“Burp 复现”“复测标准”。材料不足时说明缺少什么或尚未验证。用简短中文写清问题、复现和修复。绑定的原始材料由 ARTEX 完整附加，保持原文，不要重复粘贴。HTTP 报告说明 Burp Repeater 复现步骤，并区分实际测试与建议复测。攻击链用 text 代码块展示证据支持的步骤。"
const previousFindingReportToolDescriptionTemplateV5 = "为已登记的漏洞一次写入/更新【详细报告】和【交付报告】(Markdown 全文，整段覆盖)。finding_id 传 finding_node_id（report_finding 第一行的数字）。" + previousDeliveryReportSaveGuidance + "保存时 GO PRO 会在证据说明内成对附加全部已绑定 HTTP 请求和响应。正文按材料用途称呼，不抄写内部证据 ID 或重复报文。cvss_vector 提供完整 CVSS 4.0 Base 向量。"

const previousDeliveryReportSaveGuidanceV6 = "交付报告须包含一个漏洞名称一级标题、一行 CVSS 4.0 信息，并按顺序使用二级标题：描述、修复建议、测试过程、攻击链路、证据说明。不要添加三级标题或重复栏目。测试过程须说明工具、参数、实际结果、判据、失败尝试与未验证项；HTTP 问题须写明 Burp Repeater 的实际使用状态和复现步骤，非 HTTP 问题说明 Burp 不适用。绑定的请求和响应由 ARTEX 原文附加，不要重复粘贴。用简短中文写清问题、影响和修复。"
const previousFindingReportToolDescriptionTemplateV6 = "为已登记的漏洞一次写入/更新【详细报告】和【交付报告】(Markdown 全文，整段覆盖)。finding_id 传 finding_node_id（report_finding 第一行的数字）。" + previousDeliveryReportSaveGuidanceV6 + "保存时 GO PRO 会在证据说明内成对附加全部已绑定 HTTP 请求和响应。正文按材料用途称呼，不抄写内部证据 ID 或重复报文。cvss_vector 提供完整 CVSS 4.0 Base 向量。"

const previousDeliveryReportSaveGuidanceV7 = "交付报告须包含一个漏洞名称一级标题、一行 CVSS 4.0 信息，并按顺序使用二级标题：描述、修复建议、测试过程、攻击链路、证据说明。不要添加三级标题或重复栏目。测试过程须说明时间、实际工具与参数、结果、判据、失败尝试与未验证项；缺少时间或工具记录时分别写“测试时间：未记录”或“执行工具：未记录”。HTTP 问题须写明 Burp Repeater 的实际使用状态和复现步骤，非 HTTP 问题说明 Burp 不适用。已绑定 HTTP 请求和响应由 ARTEX 原文附加，不要重复粘贴。用简短中文写清问题、影响和修复。"
const previousFindingReportToolDescriptionTemplateV7 = "为已登记的漏洞一次写入/更新【详细报告】和【交付报告】(Markdown 全文，整段覆盖)。finding_id 传 finding_node_id（report_finding 第一行的数字）。" + previousDeliveryReportSaveGuidanceV7 + "保存时 GO PRO 会在证据说明内成对附加全部已绑定 HTTP 请求和响应。正文按材料用途称呼，不抄写内部证据 ID 或重复报文。cvss_vector 提供完整 CVSS 4.0 Base 向量。"

const previousDeliveryReportSaveGuidanceV8 = "交付报告须包含一个漏洞名称一级标题、一行 CVSS 4.0 信息，并按顺序使用二级标题：描述、修复建议、测试过程、攻击链路、证据说明。不要添加三级标题或重复栏目。测试过程必须各有一行“测试时间：”和“执行工具：”；没有记录时分别写“未记录”。还须说明参数、结果、判据、失败尝试与未验证项。HTTP 问题须写明 Burp Repeater 的实际使用状态；非 HTTP 问题只说明 Burp 不适用；协议未确认时写“协议未确认，Burp Repeater 复测未验证”，不猜协议也不写复现步骤。合成身份标记不是凭证，不要抄写或建议替换。已绑定 HTTP 请求和响应由 ARTEX 原文附加，不要重复粘贴。用简短中文写清问题、影响和修复。"
const previousFindingReportToolDescriptionTemplateV8 = "为已登记的漏洞一次写入/更新【详细报告】和【交付报告】(Markdown 全文，整段覆盖)。finding_id 传 finding_node_id（report_finding 第一行的数字）。" + previousDeliveryReportSaveGuidanceV8 + "保存时 GO PRO 会在证据说明内成对附加全部已绑定 HTTP 请求和响应。正文按材料用途称呼，不抄写内部证据 ID 或重复报文。cvss_vector 提供完整 CVSS 4.0 Base 向量。"

const previousDeliveryReportSaveGuidanceV9 = "以下结构和写作要求只适用于交付报告字段；详细报告仍保留原有章节和完整台账。交付报告须包含一个漏洞名称标题、一行 CVSS 4.0 信息，并按顺序使用二级标题：描述、修复建议、测试过程、攻击链路、证据说明。描述含“定级依据”；测试过程含“发现过程与攻击思路”“失败尝试与未验证项”“Burp 复现”；证据说明含“复测标准”。正文尽量简短，通常不超过 800 字；复杂案例可超过，不得删掉关键证据来凑长度。测试时间按记录换算为北京时间，缺失时写“未记录”。HTTP 问题说明 Burp Repeater 的实际使用情况或复测步骤。ARTEX 会附加完整原始请求和响应，不要在正文重复转述。"
const previousFindingReportToolDescriptionTemplateV9 = "为已登记的漏洞一次写入/更新【详细报告】和【交付报告】(Markdown 全文，整段覆盖)。finding_id 传 finding_node_id（report_finding 第一行的数字）。" + previousDeliveryReportSaveGuidanceV9 + "保存时 GO PRO 会在证据说明内成对附加全部已绑定 HTTP 请求和响应。正文按材料用途称呼，不抄写内部证据 ID 或重复报文。cvss_vector 提供完整 CVSS 4.0 Base 向量。"

const previousDeliveryReportSaveGuidanceV10 = `以下结构和写作要求只适用于交付报告字段；详细报告仍保留原有章节和完整台账。交付报告须包含一个漏洞名称标题、一行 CVSS 4.0 信息，并按顺序使用二级标题：描述、修复建议、测试过程、攻击链路、证据说明。描述含“定级依据”；测试过程含“发现过程与攻击思路”“失败尝试与未验证项”“Burp 复现”；证据说明含“复测标准”。正文尽量简短，通常不超过 800 字；复杂案例可超过，不得删掉关键证据来凑长度。测试时间按记录换算为北京时间，缺失时写“未记录”。HTTP 问题说明 Burp Repeater 的实际使用情况或复测步骤。ARTEX 会附加完整原始请求和响应，不要在正文重复转述。

逐项区分观察到的行为、已确认的安全影响和已确认的根因。状态码、响应头、字段变化或 CVSS 向量只能证明其显示的信息，不能单独证明跨账号访问成功、文件正文已返回或真实数据已泄露。缺少响应正文、身份/权限证明或前后状态时，明确写“未验证”；安全缺陷尚未确认时，修复建议只列需要补齐的证据，不给代码改动结论。
材料标记为合成、演示或占位时，相关身份、结果和内容只能称为样本观察，并明确未测试真实目标；不得称为真实用户资料、敏感数据或实际泄露。CVSS 涉及未观察到的影响时，说明评分前提待复核。
根因只在源码、配置或服务端日志直接支持时填写。行为已确认而根因未知时，只建议一项针对已确认行为的可观察修复结果，不推断具体实现、不列备选方案；行为尚未确认时只列补证步骤。
复现步骤和攻击链只使用记录中的身份条件、工具、命令、请求行、次数与结果；未记录时明确写未记录，不添加命令、工具、认证动作或测试结果。`
const previousFindingReportToolDescriptionTemplateV10 = "为已登记的漏洞一次写入/更新【详细报告】和【交付报告】(Markdown 全文，整段覆盖)。finding_id 传 finding_node_id（report_finding 第一行的数字）。" + previousDeliveryReportSaveGuidanceV10 + "保存时 GO PRO 会在证据说明内成对附加全部已绑定 HTTP 请求和响应。正文按材料用途称呼，不抄写内部证据 ID 或重复报文。cvss_vector 提供完整 CVSS 4.0 Base 向量。"

const findingReportToolDescription = "为已登记的漏洞一次写入/更新【详细报告】和【交付报告】(Markdown 全文，整段覆盖)。finding_id 传 finding_node_id（report_finding 第一行的数字）。" + agent.DeliveryReportSaveGuidance + "保存时 GO PRO 会在证据说明内成对附加全部已绑定 HTTP 请求和响应。正文按材料用途称呼，不抄写内部证据 ID 或重复报文。cvss_vector 提供完整 CVSS 4.0 Base 向量。"

func previousFindingReportToolDescriptions() []string {
	return []string{
		previousFindingReportToolDescription,
		previousFindingReportToolDescriptionTemplateV1,
		previousFindingReportToolDescriptionTemplateV2,
		previousFindingReportToolDescriptionTemplateV3,
		previousFindingReportToolDescriptionTemplateV4,
		previousFindingReportToolDescriptionTemplateV5,
		previousFindingReportToolDescriptionTemplateV6,
		previousFindingReportToolDescriptionTemplateV7,
		previousFindingReportToolDescriptionTemplateV8,
		previousFindingReportToolDescriptionTemplateV9,
		previousFindingReportToolDescriptionTemplateV10,
	}
}

func reporterToolDescriptionNeedsTemplateUpgrade(description string) bool {
	for _, previous := range previousFindingReportToolDescriptions() {
		if description == previous {
			return true
		}
	}
	return false
}

// finding_id remains the finding node ID used by native report callers. The

func (s *Server) upgradeReporterDefaultPrompt() {
	const flag = "reporter_prompt_delivery_report_v1"
	if value, _, _ := s.m.pg.GetSetting(flag); value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	const legacyDefaultHash = "8ba98208f6c5f2ccb103c88ef13239c4264733400c0e3dfec96d3a3572d78d39"
	if fmt.Sprintf("%x", sha256.Sum256([]byte(current))) == legacyDefaultHash {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 升级默认 prompt 失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认 prompt 已升级为同时撰写详细报告和交付报告")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存默认 prompt 迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDefaultPromptV3() {
	const flag = "reporter_prompt_delivery_report_v3"
	if value, _, _ := s.m.pg.GetSetting(flag); value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	currentHash := fmt.Sprintf("%x", sha256.Sum256([]byte(current)))
	const previousDefaultHash = "4c0afdd38b38d7fece3ee18e644a0e829b113a00a86bbb798be47457e6489949"
	const previousWorktreeDefaultHash = "5525dc3abf6563ccb4d07c6f8d40b9f417901ed61370c1175bacffb0e220c56a"
	if currentHash == previousDefaultHash || currentHash == previousWorktreeDefaultHash {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 升级默认 prompt 失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认 prompt 已升级为由 GO PRO 附加授权测试原始报文的交付报告规范")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存默认 prompt 迁移标记失败: %v", err)
	}
}

func reporterPromptNeedsTemplateUpgrade(prompt string) bool {
	return reporterPromptHashNeedsTemplateUpgrade(fmt.Sprintf("%x", sha256.Sum256([]byte(prompt))))
}

func reporterPromptHashNeedsTemplateUpgrade(hash string) bool {
	switch hash {
	case "b1ab0800d8137a0476f02d6e2b7e5380133b62f060096ad52dc412769af152c9", // 旧版默认交付规范
		"8b3000d01b7f8bdee0a4b1f4fcee3beb8350744d10144c5c2669090acffd83ed", // 补回攻击链章节的默认值
		"8f8e5a14828823f4b3ca6f255ed0a8775787bb31d08c5cb2c5576222ad2a81bd", // 旧版固定五节模板
		"169a228581af77e71037a37fb350013c6e5d9d7e3ffa80fd5ff1d2cbec2618c4", // 精简标题与树形攻击链默认值
		"66b2c31047b3b2ad974673d5cbf4462e4be4f0274b455876b5f51a5131bd151d", // 已知旧版改写标题与限制规则
		"3f39e940b17ac4ac44ce9149863c0714d9ea7c84c3f3fa7c0fd65034f07629de", // 上一版内置 Reporter 默认提示词
		"dde76414b475c7d51011383357e2b4709bcfa1a1454fa39c926f0812becf2256", // 固定五节默认提示词
		"fa49ee7b606d0bdc5d12c4432b522fb07e7a4d7599286bd2acdffe32ff462a73", // 上一版固定模板默认提示词
		"3103d7d553a88859aa582e8c9841cfbcd151caa03684d0746b9b0e2a3c0ffd6d", // 上一版五节简版默认提示词
		"c5fdbe6a4069cafda38f2c26b560c11faea0186f7554cfe472c26330950fc43f", // v10 固定报告默认提示词
		"5d1f0391ca434e3d7f3649bea87f934c639ef8f80eb9b77d26858174519e5944", // v10 加入事实边界后的默认提示词
		"8e639fbad0e554fe409bc34dc1c329992d7fb38e5f4fe8d61614a1e2c8f75138", // v11 精简事实边界提示词
		"c6c12f63c6c24062529222027333d59f49ff34e0e18ab464589d31f7b955e813", // v13 默认交付报告提示词
		"1b97167790b635b784598e7ff380ded5d798843156d9f299fd2db572a2ac53bd", // v14 默认交付报告提示词
		"5a4985c0a7839ed1a9602d2bfa26342fbce264c0608a46d081ea467904ccbf3e", // v15 默认交付报告提示词
		"92150e16f0ec293e597f4b5b0631ac1793a5515d93fb614c1449f2c79cae53df", // 当前版重复说明提示词
		"786d3a6b59b52c4d998398d297f41091d2db0187d2f47f21c3f531e9ec5489c2", // v17 事实整理提示词
		"17aa6f65e6d88922dc086b17730357c00b3ef9d55535a85d513eb3cc795ede4e", // v18 事实整理默认提示词
		"2e629b3e35fcab552a9a901419af419dfb721ebf15a654e9f8443f1c44d2d3ee", // v19 旧版 Reporter 默认提示词
		"29a290fbc2d42bce7cf282b8c4da46605ee4deac38b9cf7df2500dad13d8171f", // v20 旧版 Reporter 默认提示词
		"cf8c3a66a8230ab9bf7095d32e7025e56135010936d1f86765acc413ba441023", // v21 证据边界默认提示词
		"0b3a0eec07ad86b6302a9072399ad5cecf46cf3d21dabd0192ee5277b5191834", // v22 原样命令与证据边界默认提示词
		"54343d87df0ffdff1aeec0d3e58dd3bd23b7fb138884bc8719cc01ca5e85fe63": // v23 Burp 请求包与可读性默认提示词
		return true
	case "506d290c34bc78e4d52d1665b5e740466a379fe803b4cff2e3dc2efca090e371": // v24 必需请求包默认提示词
		return true
	case "f1850be22e070adce5879d7e6cf58e0afb6509fdc5892617751b97f700353ba9": // v25 篇幅预算与修复边界默认提示词
		return true
	case "b444692a343f054ea0685828b3c1df90e3735d279972786fa87c053134a6502e": // v26 根因与行为修复边界默认提示词
		return true
	case "26491cebbf5006c3a8d28bf29943b84bd395e3f3d55f60cffae114716be78867": // v27 合成影响与修复措施约束默认提示词
		return true
	case "c9a7020f8405687afaaca33e30f5ed968ba68b9b2fa69b340685b85ead2e467b": // v28 非 HTTP 与证据不足边界默认提示词
		return true
	case "16cc0718092b4ab57a5fd320ea70ef746da25d214e2e9ba048e13bcffca7266e": // v29 单项修复与请求覆盖默认提示词
		return true
	case "6922a24c94dcc6b2e4b1021163107aea7d3d87480fff40a79bee27a5211b5afd": // v30 合成数据机密性表述默认提示词
		return true
	case "1f5f062a02161d370dbfa89f260b2d1318941747ebc3d320a376bae4256ac086": // v31 修复措施与合成影响默认提示词
		return true
	case "b5aa7ef16999d95655823f686c42d1eeec2e8782b0f3364209cb98fffe27e716": // v32 Burp 请求与单项修复默认提示词
		return true
	case "cbb9cdfde209d33d5aee3a52581d3dbb7612b4fc0be99c0dc4076acbb10e0c52": // v33 合成范围和报告结构默认提示词
		return true
	case "487018396adc75c029f8864b55ca8d17a6b612376ea75eace5dd88a31ae15016": // v34 合成范围与攻击链默认提示词
		return true
	case "9d700f4f89005e55b28d163ce5eda116b5a0c81eb5d64c3563997a02ede09ae4": // v35 合成数据敏感资产边界默认提示词
		return true
	case "b283bbd9f8f2a3ff6c94711491b0c20ca84391ee1610cab43f749e09e6b4949b": // v36 六项交付报告结构升级前的默认提示词
		return true
	case "36b7edff884c1873973f4c07d1ad878dd4114934c29ba2c46f5a9297f2d9563a", // v37 默认提示词
		"b7b3da341c0f231f1464a68611963ea7de25a722fc20c2d4fc2c42d6502bad4a", // v37 增补写作说明
		"b1810d42660faea41acceac39b21c3fb7def52ddc34d0bcb2d792dec7e507d93", // v38 默认提示词
		"cd554551fda6c64b19cc7b90394bd7cf1bfcb9baa185b5ffbb3ab2a8a2495ac6", // v39 默认提示词
		"aafa25ea714783911df067197419e08a32e09ddb0d501d23c52d3e1a94722056", // v40 默认提示词
		"fdbf9634694918660cd5bedb01707ebd1496b896c71843cbd4a5d2619023a05f": // v41 默认提示词
		return true
	default:
		return false
	}
}


func (s *Server) upgradeReporterDeliveryTemplateV17() {
	const flag = "reporter_prompt_delivery_template_v17"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取精简提示词迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 精简默认交付报告提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已移除重复的交付报告规则")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存精简提示词迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV18() {
	const flag = "reporter_prompt_delivery_template_v18"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取事实整理提示词迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新事实整理交付报告提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已同步事实整理与证据边界规范")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存事实整理提示词迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV19() {
	const flag = "reporter_prompt_delivery_template_v19"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取报告篇幅与接口路径迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新交付报告篇幅与接口路径要求失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已同步接口路径和正文篇幅要求")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存报告篇幅与接口路径迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV20() {
	const flag = "reporter_prompt_delivery_template_v20"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取共享链路提示词迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 同步共享攻击链规范失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已同步共享攻击链规范")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存共享链路提示词迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV21() {
	const flag = "reporter_prompt_delivery_template_v21"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取证据边界提示词迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	previousDescriptions := previousFindingReportToolDescriptions()
	placeholders := make([]string, len(previousDescriptions))
	args := make([]any, 1, len(previousDescriptions)+1)
	args[0] = findingReportToolDescription
	for index, description := range previousDescriptions {
		placeholders[index] = fmt.Sprintf("$%d", index+2)
		args = append(args, description)
	}
	query := fmt.Sprintf(`UPDATE tools SET description=$1,updated_at=now()
		WHERE key='update_finding_report' AND system AND description IN (%s)`, strings.Join(placeholders, ","))
	if _, err := s.m.pg.Exec(query, args...); err != nil {
		log.Printf("[reporter] 更新报告工具证据边界说明失败: %v", err)
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新报告证据边界要求失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已同步证据、根因和样本影响边界")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存证据边界提示词迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV22() {
	const flag = "reporter_prompt_delivery_template_v22"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取独立对照提示词迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	previousDescriptions := previousFindingReportToolDescriptions()
	placeholders := make([]string, len(previousDescriptions))
	args := make([]any, 1, len(previousDescriptions)+1)
	args[0] = findingReportToolDescription
	for index, description := range previousDescriptions {
		placeholders[index] = fmt.Sprintf("$%d", index+2)
		args = append(args, description)
	}
	query := fmt.Sprintf(`UPDATE tools SET description=$1,updated_at=now()
		WHERE key='update_finding_report' AND system AND description IN (%s)`, strings.Join(placeholders, ","))
	if _, err := s.m.pg.Exec(query, args...); err != nil {
		log.Printf("[reporter] 更新报告工具独立对照说明失败: %v", err)
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新报告独立对照提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已同步独立对照、原样命令和潜在影响边界")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存独立对照提示词迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV23() {
	const flag = "reporter_prompt_delivery_template_v23"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取可复现请求包提示词迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新 Burp 请求包与可读性规则失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已同步 Burp 请求包、通俗表达和攻击链结果规则")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存可复现请求包提示词迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV24() {
	const flag = "reporter_prompt_delivery_template_v24"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取必需 Burp 请求包迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新必需 Burp 请求包规则失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已要求所有 HTTP 报告附 Burp 请求包")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存必需 Burp 请求包迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV25() {
	const flag = "reporter_prompt_delivery_template_v25"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取正文篇幅预算迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新正文篇幅预算提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已同步字段篇幅预算与事实去重规则")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存正文篇幅预算迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV26() {
	const flag = "reporter_prompt_delivery_template_v26"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取行为修复建议迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新行为修复建议提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已同步根因与行为修复边界")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存行为修复建议迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV27() {
	const flag = "reporter_prompt_delivery_template_v27"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取合成材料与单一修复措施迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新合成材料与单一修复措施提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已禁止将合成样本描述为真实泄露，并要求单一修复措施")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存合成材料与单一修复措施迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV28() {
	const flag = "reporter_prompt_delivery_template_v28"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取非 HTTP 与证据不足迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新非 HTTP 与证据不足提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已禁止非 HTTP 场景虚构请求，并收紧证据不足时的修复建议")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存非 HTTP 与证据不足迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV29() {
	const flag = "reporter_prompt_delivery_template_v29"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取修复措施与请求覆盖迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新修复措施与请求覆盖提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已明确单一修复措施并要求逐条核对重复请求")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存修复措施与请求覆盖迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV30() {
	const flag = "reporter_prompt_delivery_template_v30"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取单项修复建议迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新单项修复建议提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已固定常见修复措施并强化报告结构检查")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存单项修复建议迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV31() {
	const flag = "reporter_prompt_delivery_template_v31"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取合成数据影响表述迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新合成数据影响表述提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已区分合成数据与潜在机密性影响")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存合成数据影响表述迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV32() {
	const flag = "reporter_prompt_delivery_template_v32"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取 Burp 请求与修复措施迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新 Burp 请求与单项修复提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已补齐 Burp 请求并收敛修复措施")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存 Burp 请求与修复措施迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV33() {
	const flag = "reporter_prompt_delivery_template_v33"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取合成机密性边界迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新合成机密性边界提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已限定合成材料的机密性结论")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存合成机密性边界迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV34() {
	const flag = "reporter_prompt_delivery_template_v34"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取合成范围与请求规范迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新合成范围与请求规范提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已明确合成样本范围并要求规范化 Burp 请求和攻击链")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存合成范围与请求规范迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV35() {
	const flag = "reporter_prompt_delivery_template_v35"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取攻击链分组迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新攻击链分组提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已要求攻击链分组使用树枝标记")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存攻击链分组迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateV36() {
	const flag = "reporter_prompt_delivery_template_v36"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取合成文件敏感资产边界迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 更新合成文件敏感资产边界提示词失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认提示词已区分合成文件与真实敏感资产")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存合成文件敏感资产边界迁移标记失败: %v", err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplateVersion(flag string) {
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取交付报告模板迁移标记 %s 失败: %v", flag, err)
		return
	} else if value == "true" {
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		updated, err := s.m.pg.UpgradePromptIfCurrent(agentRow.ID, current, agent.ReporterDefaultPrompt)
		if err != nil {
			log.Printf("[reporter] 更新默认交付报告模板失败: %v", err)
			return
		}
		if updated {
			log.Printf("[reporter] 已更新默认交付报告模板")
		}
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存交付报告模板迁移标记 %s 失败: %v", flag, err)
	}
}

func (s *Server) upgradeReporterDeliveryTemplate() {
	const flag = "reporter_prompt_delivery_template_v16"
	value, _, err := s.m.pg.GetSetting(flag)
	if err != nil {
		log.Printf("[reporter] 读取固定模板迁移标记失败: %v", err)
		return
	}
	if value == "true" {
		return
	}
	// Only refresh the known stock description; edited schema and bindings stay
	// authoritative, while runtime guidance still explains the save contract.
	previousDescriptions := previousFindingReportToolDescriptions()
	placeholders := make([]string, len(previousDescriptions))
	args := make([]any, 1, len(previousDescriptions)+1)
	args[0] = findingReportToolDescription
	for index, description := range previousDescriptions {
		placeholders[index] = fmt.Sprintf("$%d", index+2)
		args = append(args, description)
	}
	query := fmt.Sprintf(`UPDATE tools SET description=$1,updated_at=now()
	WHERE key='update_finding_report' AND system AND description IN (%s)`, strings.Join(placeholders, ","))
	if _, err := s.m.pg.Exec(query, args...); err != nil {
		log.Printf("[reporter] 更新固定模板工具说明失败: %v", err)
		return
	}
	agentRow, err := s.m.pg.GetAgentByKey("reporter")
	if err != nil {
		log.Printf("[reporter] 读取 agent 失败: %v", err)
		return
	}
	if agentRow == nil {
		return
	}
	current, err := s.m.pg.CurrentPrompt(agentRow.ID)
	if err != nil {
		log.Printf("[reporter] 读取 prompt 失败: %v", err)
		return
	}
	if reporterPromptNeedsTemplateUpgrade(current) {
		if _, err := s.m.pg.ResetPromptToDefault(agentRow.ID, agent.ReporterDefaultPrompt); err != nil {
			log.Printf("[reporter] 升级固定交付模板失败: %v", err)
			return
		}
		log.Printf("[reporter] 默认 prompt 已升级为明确证据来源和简明交付规范")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存固定模板 prompt 迁移标记失败: %v", err)
	}
}

// unbindGoalMetDefault removes goal_met's default "planner" binding ONCE (guarded by
// a settings flag), so existing DBs match the new default of NO agent. goal_met bypasses
// per-goal prove_goal to declare the whole task done — powerful/risky and redundant with
// the prove_goal→auto-complete path — so it ships unbound; users can re-bind it per agent

// reporterToolCallMessage 必须无条件要求先读一次 get_finding_traffic 再写报告。
// 该工具是只读的、「不依赖捕获开关」,自动绑定关不关都能读到人工绑定的证据。若这里
// 写成「启用自动绑定才读」,默认关闭配置下 reporter 就不会传 evidence_version,
// SetFindingReportVersionByNodeID 便按 legacy 语义写 -1,漏洞详情与 Markdown 导出
// 从此常驻「证据已变更，报告待更新」,而 UI 上没有任何入口能把它清掉。
const reporterToolCallMessageV2 = "上面刚有一个漏洞被 report_finding 登记。请读取返回 JSON 的 finding_id（独立漏洞记录 ID）与 finding_node_id（探索节点 ID），" +
	"先用 get_finding_traffic(finding_id) 读取当前证据清单及其 version（空清单是正常情况，照常写报告）；" +
	"若运行指引启用自动绑定，在读取前先核实并关联本次漏洞的流量。节点详情使用 finding_node_id。" +
	"最后调用 update_finding_report(finding_id=finding_node_id, report, evidence_version=实际读取版本) 保存，" +
	"evidence_version 必须传，否则报告会被永久标记为待更新。不要混用两种编号。"

const reporterToolCallMessageV3 = "上面刚有一个漏洞被 report_finding 登记。请读取返回 JSON 的 finding_id（独立漏洞记录 ID）与 finding_node_id（探索节点 ID），" +
	"先用 get_finding_traffic(finding_id) 读取当前证据清单及其 version（空清单是正常情况，照常写报告）；" +
	"若运行指引启用自动绑定，在读取前先核实并关联本次漏洞的流量。节点详情使用 finding_node_id。" +
	"基于同一组证据一次写出详细报告和面向开发修复的交付报告，并给出完整 CVSS 4.0 Base 向量；交付报告修复建议只写证据支持的必要改动，不估算无依据的工期或成本。" +
	"交付报告按漏洞名称、CVSS 4.0 Base 向量/评分/等级、漏洞描述、修复建议、测试过程、攻击过程和证据来源组织。CVSS 三行须使用固定格式：- **CVSS 4.0 Base 向量（CVSS-B）**：...；- **CVSS 4.0 评分**：...；- **漏洞等级**：...。" +
	"不要在正文复制已绑定的 HTTP 报文；GO PRO 会在保存报告时附加完整原始请求和响应。任务证据或执行记录中若有未绑定的原始报文，可按原文引用并注明来源，不做脱敏，不得编造。" +
	"最后调用 update_finding_report(finding_id=finding_node_id, report, delivery_report, cvss_vector, evidence_version=实际读取版本) 一次保存两份报告；" +
	"evidence_version 必须传，否则报告会被永久标记为待更新。不要混用两种编号。"

const reporterToolCallMessageV4 = "上面刚有一个漏洞被 report_finding 登记。请读取返回 JSON 的 finding_id（独立漏洞记录 ID）与 finding_node_id（探索节点 ID），" +
	"先用 get_finding_traffic(finding_id) 读取当前证据清单及其 version（空清单是正常情况，照常写报告）；" +
	"若运行指引启用自动绑定，在读取前先核实并关联本次漏洞的流量。节点详情使用 finding_node_id。" +
	"基于同一组证据一次写出详细报告和面向开发修复的交付报告，并给出完整 CVSS 4.0 Base 向量；交付报告修复建议只写证据支持的必要改动，不估算无依据的工期或成本。" +
	"交付报告必须单独使用 Markdown 二级标题“攻击链路”，按实际发生顺序说明利用前提、每一步请求或操作、系统响应和最终已证实影响，并对应证据；缺失或未验证的步骤明确标出，不使用箭头缩写，不把推测写成事实。" +
	"交付报告按漏洞名称、CVSS 4.0 Base 向量/评分/等级、漏洞描述、修复建议、测试过程、攻击链路、发现路径和证据来源组织。CVSS 三行须使用固定格式：- **CVSS 4.0 Base 向量（CVSS-B）**：...；- **CVSS 4.0 评分**：...；- **漏洞等级**：...。" +
	"不要在正文复制已绑定的 HTTP 报文；GO PRO 会在保存报告时附加完整原始请求和响应。任务证据或执行记录中若有未绑定的原始报文，可按原文引用并注明来源，不做脱敏，不得编造。" +
	"最后调用 update_finding_report(finding_id=finding_node_id, report, delivery_report, cvss_vector, evidence_version=实际读取版本) 一次保存两份报告；" +
	"evidence_version 必须传，否则报告会被永久标记为待更新。不要混用两种编号。"

const reporterToolCallMessageV2Legacy = "上面刚有一个漏洞被 report_finding 登记。请读取返回 JSON 的 finding_id（独立漏洞记录 ID）与 finding_node_id（探索节点 ID），" +
	"先用 get_finding_traffic(finding_id) 读取当前证据清单及其 version（空清单是正常情况，照常写报告）；" +
	"若运行指引启用自动绑定，在读取前先核实并关联本次漏洞的流量。节点详情使用 finding_node_id。" +
	"基于同一组证据一次写出详细报告和面向开发修复的交付报告，并给出完整 CVSS 4.0 Base 向量；交付报告修复建议只写证据支持的必要改动，不估算无依据的工期或成本。" +
	"交付报告按漏洞名称、CVSS 4.0 Base 向量/评分/等级、漏洞描述、修复建议、测试过程、攻击链路、发现路径、Burp 复测请求和返回包组织。CVSS 三行须使用固定格式：- **CVSS 4.0 Base 向量（CVSS-B）**：...；- **CVSS 4.0 评分**：...；- **漏洞等级**：...。" +
	"只在已绑定真实 HTTP 流量时填写 Burp 请求/响应，保留证据原文，不编造报文。" +
	"最后调用 update_finding_report(finding_id=finding_node_id, report, delivery_report, cvss_vector, evidence_version=实际读取版本) 一次保存两份报告；" +
	"evidence_version 必须传，否则报告会被永久标记为待更新。不要混用两种编号。"

// Keep legacy text independent of current rules so saved stock triggers remain recognizable.
const reporterLegacySaveGuidanceV5 = "交付报告必须包含一个一级标题和一行 CVSS 4.0 信息。一级标题就是漏洞名称，不再另写“漏洞名称”字段；CVSS 向量、分数和等级只写一次。二级标题按顺序固定为：描述、修复、测试过程、攻击链路、证据说明；各节非空。描述内必须有三级标题“定级依据”；测试过程内必须有“发现过程与攻击思路”“失败尝试与未验证项”；证据说明内必须有“Burp 复现”“复测标准”。攻击链路必须包含 text 代码块树形图，写清起点和至少一条带内容的分支，并说明功能来源、接口或工具和实际结果。测试记录写清工具参数、判据和时间。缺少证据写“未验证”，不得补造；格式错误时按工具反馈补齐后重新保存。"

const reporterToolCallMessageV5 = "上面刚有一个漏洞被 report_finding 登记。请读取返回 JSON 的 finding_id（独立漏洞记录 ID）与 finding_node_id（探索节点 ID），" +
	"用 get_task_node_detail 和执行记录取全本次漏洞的发现线索、攻击思路、测试项、工具参数、判据、时间、失败尝试及未验证项；" +
	"先按运行指引核实并关联已有流量，再用 get_finding_traffic(finding_id) 读取当前证据清单及 version（空清单可正常写报告，不猜测流量编号）。" +
	"基于同组证据一次写出详细报告和面向开发修复的交付报告。" + reporterLegacySaveGuidanceV5 +
	"攻击链路用简短树形逐步写出身份条件、操作、响应和影响，并对应测试记录；提供可在 Burp Repeater 复现的完整请求及会话、发送方式和判据，未实际在 Burp 验证要说明。" +
	"GO PRO 会在证据说明内成对附加绑定报文；未绑定原始包按真实来源引用，不虚构、不把其他账号记录贴作本次证据。" +
	"最后调用 update_finding_report(finding_id=finding_node_id, report, delivery_report, cvss_vector, evidence_version=实际读取版本) 一次保存两份报告；格式不符合工具反馈时补齐后重试。"

const reporterToolCallMessageV6 = "上面刚有一个漏洞被 report_finding 登记。请读取返回 JSON 的 finding_id（独立漏洞记录 ID）与 finding_node_id（探索节点 ID），" +
	"用 get_task_node_detail 和执行记录还原漏洞发现路径、测试项、工具参数、判据、时间、失败尝试及未验证项；先按运行指引核实并关联已有流量，再用 get_finding_traffic(finding_id) 读取证据清单及 version。" +
	"基于同组证据一次写出详细报告和开发交付报告。交付报告标题就是漏洞名称，不要重复写“漏洞名称”字段；CVSS 向量、评分和等级合并为一行。" +
	"攻击链路必须用简短树形图，按页面或功能来源、用户操作、前端请求、HTTP 接口方法与路径、服务端实际处理、业务结果说明过程。接口路径单独成行，不要在描述或路径后加括号解释；非 HTTP 漏洞写执行入口和命令，不编接口。每一步对应实际证据，缺失部分写“未验证”。" +
	"按固定五节模板撰写，中文短句，避免内部术语，避免重复标题、接口清单、CVSS 信息和完整报文。已绑定报文由 GO PRO 自动附加；未绑定原始报文按实际来源完整引用，不编造。" +
	"最后调用 update_finding_report(finding_id=finding_node_id, report, delivery_report, cvss_vector, evidence_version=实际读取版本) 一次保存两份报告；格式不符合工具反馈时补齐后重试。"

const reporterToolCallMessageV7 = "上面刚有一个漏洞被 report_finding 登记。请从返回 JSON 取得 finding_id（独立漏洞记录 ID）和 finding_node_id（探索节点 ID）。" +
	"读取本漏洞节点、相关执行记录和已有材料，核对实际观察、成立条件、未验证影响及证据位置。按运行指引关联已有流量，并用 get_finding_traffic(finding_id) 取得证据清单及 version。" +
	"按当前交付规范写详细报告和交付报告；正文用具体用途称呼材料，不抄写内部证据 ID。已绑定报文由 GO PRO 自动附加，其他材料按真实来源引用，不编造或为补证据重新探测目标。" +
	"最后调用 update_finding_report(finding_id=finding_node_id, report, delivery_report, cvss_vector, evidence_version=实际读取的 version) 一次保存两份报告，按明确的保存错误修正后重试。"

const reporterToolCallMessageV8 = "上面刚有一个漏洞被 report_finding 登记。请从返回 JSON 取得 finding_id（独立漏洞记录 ID）和 finding_node_id（探索节点 ID）。" +
	"读取本漏洞节点、执行记录和原始材料，核对发现思路、成立条件、实际操作、结果、失败尝试、未验证影响及证据位置；旧报告和执行摘要只作线索。按运行指引核对已有流量，并用 get_finding_traffic(finding_id) 取得证据清单及 version。" +
	"一次写出详细报告和交付报告。交付报告按固定顺序使用“描述、修复、测试过程、攻击链路、证据说明”五节，并保留“定级依据”“发现过程与攻击思路”“失败尝试与未验证项”“Burp 复现”“复测标准”子标题。详细报告保留完整工具参数、时间和逐项结果；交付正文只写复现必需的账号或会话、关键参数、操作顺序和判据，其他细节不重复。原始报文由 ARTEX 完整附加。" +
	"最后调用 update_finding_report(finding_id=finding_node_id, report, delivery_report, cvss_vector, evidence_version=实际读取的 version) 一次保存两份报告。"

const reporterToolCallMessageV9 = "上面刚有一个漏洞被 report_finding 登记。请从返回 JSON 取得 finding_id（独立漏洞记录 ID）和 finding_node_id（探索节点 ID）。" +
	"读取本漏洞节点、对应执行记录和原始材料，核对实际操作、工具参数、时间、结果、失败尝试和未验证事项；摘要与旧报告只作线索。按运行指引核对已有流量，并用 get_finding_traffic(finding_id) 取得证据版本。" +
	"一次写出详细报告和交付报告。详细报告保留完整测试台账；交付报告只用固定的五节二级标题，不增加子标题，用短句说明问题、复现和修复。HTTP 测试在“测试过程”写明 Burp Repeater 实际使用状态和步骤；未实际使用时明确标为建议复测。ARTEX 会附加完整绑定报文，正文不重复粘贴。" +
	"最后调用 update_finding_report(finding_id=finding_node_id, report, delivery_report, cvss_vector, evidence_version=实际读取的 version) 一次保存两份报告。"

const reporterToolCallMessageV10 = "上面刚有一个漏洞被 report_finding 登记。请从返回 JSON 取得 finding_id（独立漏洞记录 ID）和 finding_node_id（探索节点 ID）。" +
	"读取本漏洞节点、相关执行记录和原始证据。执行记录和报文优先于漏洞摘要、旧报告和 worker 总结；先整理成立条件、实际操作、观察结果、未验证影响和证据位置。" +
	"一次写出详细报告和交付报告。详细报告保留完整工具参数、时间、失败记录、哈希和证据索引；交付报告按固定五节及其必需子标题撰写，只保留开发理解问题、复现和修复所需内容，不重复执行台账。时间用北京时间；仅在先后顺序或时间条件影响结论时保留准确时间。HTTP 测试在测试过程中写明 Burp Repeater 实际使用情况，未使用时给建议步骤并标记未验证。GO PRO 会在末尾附加已绑定的原始请求和响应，正文不重复粘贴。" +
	"保存前由当前 Reporter 自查事实、复现条件、影响边界、攻击链和证据引用；不要补造缺失事实。只根据明确的格式错误作必要修正，不无限重试。" +
	"最后调用 update_finding_report(finding_id=finding_node_id, report, delivery_report, cvss_vector, evidence_version=实际读取的 version) 一次保存两份报告。"

const reporterToolCallMessageV11 = "漏洞登记后，读取漏洞节点、对应执行记录和原始证据，核对实际操作、结果、失败和未验证事项。按 Reporter 提示词中的固定结构写详细报告与交付报告；不要补造缺失事实。最后一次调用 update_finding_report 保存两份报告，使用实际读取的证据版本。"

const reporterToolCallMessage = reporterToolCallMessageV11

// 旧版触发消息(0.3.8 及更早)。只有仍与它逐字相同的记录才会被迁移覆盖，用户改过的保持原样。
const reporterToolCallMessageV1 = "上面刚有一个漏洞被 report_finding 登记。请从触发上下文里取出 finding_id" +
	"（工具返回 \"finding recorded: <id>\" 里的数字）与任务 id，按你的职责撰写该漏洞的详细报告，" +
	"最后调用 update_finding_report(finding_id, report) 保存。"

func reporterTriggerMessageNeedsUpgrade(message string) bool {
	switch message {
	case reporterToolCallMessageV1, reporterToolCallMessageV2, reporterToolCallMessageV2Legacy,
		reporterToolCallMessageV3, reporterToolCallMessageV4, reporterToolCallMessageV5, reporterToolCallMessageV6, reporterToolCallMessageV7, reporterToolCallMessageV8, reporterToolCallMessageV9, reporterToolCallMessageV10:
		return true
	default:
		return false
	}
}

func (s *Server) upgradeReporterTriggerMessageV11() {
	const flag = "reporter_trigger_delivery_report_v11"
	if value, _, err := s.m.pg.GetSetting(flag); err != nil {
		log.Printf("[reporter] 读取精简触发消息迁移标记失败: %v", err)
		return
	} else if value == "true" {
		return
	}
	triggers, err := s.m.pg.ListTriggersFor("reporter")
	if err != nil {
		log.Printf("[reporter] 读取触发器失败: %v", err)
		return
	}
	for _, trigger := range triggers {
		if !trigger.OnToolCall || trigger.ToolCallMessage != reporterToolCallMessageV10 {
			continue
		}
		trigger.ToolCallMessage = reporterToolCallMessage
		if err := s.m.pg.UpdateTrigger(trigger); err != nil {
			log.Printf("[reporter] 精简触发消息失败: %v", err)
			return
		}
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存精简触发消息迁移标记失败: %v", err)
	}
}

// Existing installations keep editable triggers, so only known stock messages
// can receive new guidance without overwriting the user's workflow.
func (s *Server) upgradeReporterTriggerMessage() {
	const flag = "reporter_trigger_delivery_report_v10"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	triggers, err := s.m.pg.ListTriggersFor("reporter")
	if err != nil {
		log.Printf("[reporter] 读取触发器失败: %v", err)
		return
	}
	for _, t := range triggers {
		if !t.OnToolCall || !reporterTriggerMessageNeedsUpgrade(t.ToolCallMessage) {
			continue // 用户改过或不是 finding 触发器，不动。
		}
		t.ToolCallMessage = reporterToolCallMessage
		if err := s.m.pg.UpdateTrigger(t); err != nil {
			log.Printf("[reporter] 升级触发消息失败: %v", err)
			return
		}
		log.Printf("[reporter] 触发消息已升级为固定五节交付报告规范")
	}
	if err := s.m.pg.SetSetting(flag, "true"); err != nil {
		log.Printf("[reporter] 保存触发消息迁移标记失败: %v", err)
	}
}
