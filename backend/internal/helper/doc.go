// Package helper runs the helper-model tasks (session titles, branch names, sidebar summaries, commit and pull
// request text) through github.com/trick77/toolkit/llmwire, never Anthropic, and derives them without a model when
// BACKEND_HELPER_MODEL is unset. Host and key are llmwire's own variables (LLMWIRE_<PROVIDER>_API_KEY), read by
// llmwire, never a Flow setting. Owner: helper-model area (docs/ownership.md).
package helper
