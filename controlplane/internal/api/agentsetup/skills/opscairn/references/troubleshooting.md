# Resolve connection and execution problems

- **Connection unavailable.** Check that the user chose the correct Panel and that the endpoint ends in `/api/mcp`. Confirm the public origin and the two OAuth discovery routes with the administrator. A login page or HTML response at a metadata endpoint suggests a proxy routing issue.
- **Authorization expired or revoked.** Use the client's ordinary OAuth flow. Never copy passwords, codes, callback links or tokens into chat. A new grant cannot resume work belonging to the old one.
- **Missing tool.** Refresh tool discovery. The list reflects the user's permissions, the grant, selected resources and configured features such as the SSH certificate issuer. File edits require read and write permission. A tool can still refuse a specific target. Explain the missing access without switching identities.
- **Unavailable target.** Check the original Agent, saved SSH connection or database and tell the user what is unavailable. A different account or transport may have different privileges.
- **Missing session or uncertain outcome.** Preserve the work, session and execution IDs. Try `execution_get_status` or `execution_get_output` when authorized. Distinguish a dispatched operation from a confirmed result. If the original operation cannot be checked, use a permitted independent observation or report the uncertainty. Never repeat a mutation with an unknown result.
- **Cancellation or revocation.** Verify cancellation separately. Revoking access stops future authorized use. It cannot recall delivered data or undo a command that already ran.

Report the affected target, observed state and any safe next check. Omit tokens, secret values and unnecessary output.
