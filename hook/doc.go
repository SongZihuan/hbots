// Package hook is the callback counterpart of the cron subsystem.
//
// cron triggers pipelines on a schedule. hook triggers pipelines when an
// external service posts a callback to POST /v1/hooks/{name}. Both are
// top-level peer modules: they accept a filled Config, do not read files or
// environment variables, do not import botgate or sibling subsystems, and are
// assembled only by hbots. hbots injects secret lookup and a pipeline Runner,
// then mounts the HTTP handler. The hook module owns header verification,
// persistence, deduplication, and asynchronous pipeline dispatch.
package hook
