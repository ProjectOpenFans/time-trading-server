function element(tag, text) {
  const node = document.createElement(tag);
  node.textContent = text;
  return node;
}

function action(label, click) {
  const button = element("button", label);
  button.type = "button";
  button.addEventListener("click", click);
  return button;
}

function renderCard(card) {
  const section = document.createElement("div");
  section.className = "conversation-card";
  if (card.type === "buy_request") {
    const draft = card.data;
    section.append(element("strong", draft.title || "未命名求购草稿"));
    if (draft.expected_total_price_cents != null) {
      const cents = JSON.stringify(draft.expected_total_price_cents).padStart(3, "0");
      section.append(element("p", "预期总价 " + cents.slice(0, -2) + "." + cents.slice(-2) + " 元"));
    }
    if (draft.private_notes) section.append(element("p", "私密备注 · " + draft.private_notes));
  } else {
    section.append(element("strong", card.type), element("pre", JSON.stringify(card.data, null, 2)));
  }
  return section;
}

export function showConversation(root, pattern, data, field, navigate) {
  const detailRoute = "GET /api/conversations/:conversationId";
  const sendRoute = "POST /api/conversations/:conversationId/messages";
  if (pattern === "/api/conversations" && data.items) {
    const list = document.createElement("div");
    list.className = "example-buttons";
    for (const item of data.items) {
      const id = JSON.stringify(item.id);
      list.append(action("#" + id + " " + item.title + " · " + (item.last_message_preview || "尚无消息"), () => {
        field("conversationId").value = id;
        navigate(detailRoute, true);
      }));
    }
    root.append(list);
    return;
  }
  if (data.conversation) field("conversationId").value = JSON.stringify(data.conversation.id);
  if (data.pinned_cards?.length) {
    root.append(element("h3", "当前常驻卡片"));
    for (const card of data.pinned_cards) {
      const view = renderCard(card);
      if (card.type === "buy_request" && card.data.status === "draft") {
        view.append(action("编辑求购草稿", () => {
          field("id").value = JSON.stringify(card.data.id);
          navigate("PATCH /api/buy-requests/:id", false);
        }));
      }
      root.append(view);
    }
  }
  const messages = data.messages?.items ?? data.items ?? [data.message, data.reply].filter(Boolean);
  if (messages.length) root.append(element("h3", "消息"));
  for (const message of messages) {
    const item = document.createElement("article");
    const id = JSON.stringify(message.id);
    const sender = JSON.stringify(message.sender_participant_id);
    const self = sender === JSON.stringify(data.self_participant_id) || message === data.message;
    item.append(element("strong", "#" + id + " · " + (self ? "我" : "参与者 #" + sender)));
    if (message.text) item.append(element("p", message.text));
    for (const card of message.cards) item.append(renderCard(card));
    if (self && message.client_message_id) {
      item.append(action("重试这条消息", () => {
        field("client_message_id").value = message.client_message_id;
        field("text").value = message.text;
        navigate(sendRoute, true);
      }));
    }
    root.append(item);
  }
  if (data.message && data.reply === null) root.append(element("p", "消息已保存，暂无回复。"));
}
