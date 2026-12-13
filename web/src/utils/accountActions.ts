import type { SessionView } from '../types'

type Sessions = Record<string, Pick<SessionView, 'stage' | 'team_id'>>

// An online member owned by another team can be transferred, but its window
// must stay outside this team's layout and minimize commands until then.
export function accountActions(ids: readonly string[], sessions: Sessions, teamId?: string) {
  let running = 0
  let offline = 0
  let transferable = 0
  for (const id of ids) {
    const session = sessions[id]
    if (!session || session.stage === 'error') offline++
    else if (teamId && session.team_id !== teamId) transferable++
    else running++
  }
  const launch = offline ? 'login' : transferable ? 'transfer' : null
  const title = transferable
    ? offline ? `登录 ${offline} 个账号，并将 ${transferable} 个运行中的账号转入本组` : `将 ${transferable} 个运行中的账号转入本组，保留游戏进度`
    : '登录尚未运行的账号'
  return { running, offline, transferable, launch, title }
}
