// Package chattools decides the Flow chat's read-only tool calls (flowdproto.ControlChatTool): compact JSON of what
// Flow keeps of the sandbox, built from the areas' read methods and answered to the chat's tool server through flowd.
// Only a live Flow chat whose answer is being produced calls them, and nothing here writes. The caller is known to
// flowd alone (its own check of the session's MCP token): no token binding runs through here, and every value read
// is the owner's own data, read-only. Owner: chats area (docs/ownership.md).
package chattools
