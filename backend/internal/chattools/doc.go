// Package chattools decides the Flow chat's tool calls (flowdproto.ControlChatTool): compact JSON of what Flow keeps
// of the sandbox, built from the areas' read methods and answered to the chat's tool server through flowd. Only a
// live Flow chat whose answer is being produced calls them. The one write is propose_action's proposal row: it
// executes nothing (a proposed session is not started either), only the owner's apply does (chats.Service.Apply), so a
// model's error can never act unasked. The caller is known to flowd alone (its own check of the session's MCP token): no token binding runs through here, and
// every value read is the owner's own data. Owner: chats area (docs/ownership.md).
package chattools
