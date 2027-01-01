// Package archivesearch finds archived sessions by meaning: it keeps one embedding vector per archived session, made
// from its title and recap by an embeddings model through llmwire, and ranks them against a query's. What is still to
// embed follows from the rows alone (due), there is no queue: a new archive, a recap that changed, a new model and a
// call that failed are all the same case. Every call is metered as a helper call.
package archivesearch
