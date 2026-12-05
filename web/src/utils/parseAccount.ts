export interface ParsedAccount {
  username: string
  password: string
  remark: string
  delimiterHint: string
}

export interface BatchParsedItem {
  lineNo: number
  username: string
  password: string
  remark: string
}

export interface BatchParseResult {
  valid: BatchParsedItem[]
  invalidLines: number[]
}

/**
 * Parses multi-line batch account text (one account per non-empty line).
 * When passwordOptional is true (e.g. QQ Game Hall), single-column account/QQ lines are also accepted.
 */
export function parseBatchAccounts(raw: string, passwordOptional = false): BatchParseResult {
  const normalized = (raw || '').replace(/\r\n/g, '\n').replace(/\r/g, '\n')
  const rawLines = normalized.split('\n')
  const valid: BatchParsedItem[] = []
  const invalidLines: number[] = []

  for (let i = 0; i < rawLines.length; i++) {
    const line = rawLines[i].trim()
    if (!line) continue
    const parsed = parseQuickAccount(line, passwordOptional)
    if (parsed) {
      valid.push({
        lineNo: i + 1,
        username: parsed.username,
        password: parsed.password,
        remark: parsed.remark,
      })
    } else {
      invalidLines.push(i + 1)
    }
  }
  return { valid, invalidLines }
}

/**
 * Parses a single pasted account string into { username, password, remark }.
 * Supports common player formats:
 * - Delimiters: "----", Tab, "|", ",", ";", "、", ":", whitespace, "/", "-"
 * - Labeled text (single-line or multi-line): "账号：xxx 密码：yyy 备注：zzz"
 * - Multi-line (2 or 3 lines): line1=username, line2=password, line3=remark
 * Remark is optional and preserves any internal spaces/symbols.
 */
export function parseQuickAccount(raw: string, passwordOptional = false): ParsedAccount | null {
  const input = (raw || '').replace(/\r\n/g, '\n').replace(/\r/g, '\n').trim()
  if (!input) return null

  // 1. Key-value labeled format (e.g. "账号：abc 密码：123 备注：大号" or multi-line labeled)
  const labeled = parseLabeledAccount(input, passwordOptional)
  if (labeled) return labeled

  // 2. Plain multi-line format (2 or 3 non-empty lines)
  const lines = input
    .split('\n')
    .map((l) => l.trim())
    .filter((l) => l.length > 0)

  if (lines.length >= 2 && lines.length <= 3) {
    const u = stripInlinePrefix(lines[0])
    const p = stripInlinePrefix(lines[1])
    const r = lines[2] ? stripInlinePrefix(lines[2]) : ''
    if (isValidCredToken(u) && isValidCredToken(p)) {
      return { username: u, password: p, remark: r, delimiterHint: '换行' }
    }
  }

  // If multi-line had > 3 lines, only try parsing the first non-empty line for single-account mode
  const singleLine = lines[0] || input

  // 3. Single-line delimiter cascade (ordered from strongest structural separators to weakest)
  // Using max 2 splits so remarks containing spaces or symbols stay completely intact.
  const strategies: Array<{ name: string; re: RegExp }> = [
    { name: '----', re: /\s*-{2,}\s*/ },
    { name: 'Tab', re: /\t+/ },
    { name: '|', re: /\s*[|｜]+\s*/ },
    { name: '分号', re: /\s*[;；]+\s*/ },
    { name: '逗号', re: /\s*[,，、]+\s*/ },
    { name: '冒号', re: /\s*[:：]+\s*/ },
    { name: '空格', re: /\s+/ },
    { name: '斜杠', re: /\s*[/\\]+\s*/ },
    { name: '-', re: /\s*-\s*/ },
  ]

  for (const st of strategies) {
    const parts = splitMaxThree(singleLine, st.re)
    if (!parts) continue
    const [u, p, r] = parts
    // Crucial guard: neither username nor password can contain whitespace.
    // This prevents splitting inside passwords like "ddt-user pass:123 大号" on ":" or "-".
    if (isValidCredToken(u) && isValidCredToken(p)) {
      return { username: u, password: p, remark: r, delimiterHint: st.name }
    }
  }

  // 4. Optional-password channel fallback: single clean token (e.g. a QQ number for QR / quick login)
  if (passwordOptional) {
    const tok = stripInlinePrefix(singleLine)
    if (isValidCredToken(tok)) {
      return { username: tok, password: '', remark: '', delimiterHint: '免密账号' }
    }
  }

  return null
}

function splitMaxThree(text: string, sep: RegExp): [string, string, string] | null {
  const g = new RegExp(sep.source, 'g')
  const matches: Array<{ index: number; len: number }> = []
  let m: RegExpExecArray | null
  while ((m = g.exec(text)) !== null) {
    if (m[0].length === 0) {
      g.lastIndex++
      continue
    }
    matches.push({ index: m.index, len: m[0].length })
    if (matches.length >= 2) break
  }
  if (matches.length === 0) return null

  const first = text.slice(0, matches[0].index).trim()
  if (matches.length === 1) {
    const second = text.slice(matches[0].index + matches[0].len).trim()
    if (!first || !second) return null
    return [first, second, '']
  }

  const second = text.slice(matches[0].index + matches[0].len, matches[1].index).trim()
  const third = text.slice(matches[1].index + matches[1].len).trim()
  if (!first || !second) return null
  return [first, second, third]
}

function parseLabeledAccount(input: string, passwordOptional = false): ParsedAccount | null {
  // Match Chinese/English labels like 账号/帐号/用户名/QQ/user, 密码/pwd/pass, 备注/名称/remark/note
  const uMatch = input.match(/(?:账[号户]|帐[号户]|用户名?|qq号?|user(?:name)?|account|id)\s*[:：=]\s*([^\s,，;；|｜\n]+)/i)
  const pMatch = input.match(/(?:密码|口令|pass(?:word)?|pwd)\s*[:：=]\s*([^\s,，;；|｜\n]+)/i)
  if (!uMatch) return null
  if (!pMatch && !passwordOptional) return null

  const rMatch = input.match(/(?:备注|名称|名字|昵称|角色|说明|remark|note|name)\s*[:：=]\s*([^\n,，;；|｜]+)/i)
  const u = uMatch[1].trim()
  const p = pMatch ? pMatch[1].trim() : ''
  const r = rMatch ? rMatch[1].trim() : ''
  if (!isValidCredToken(u)) return null
  if (!passwordOptional && !isValidCredToken(p)) return null
  return { username: u, password: p, remark: r, delimiterHint: '标签' }
}

function stripInlinePrefix(line: string): string {
  return line
    .replace(/^(?:账[号户]|帐[号户]|用户名?|qq号?|密码|口令|备注|名称|名字|user(?:name)?|account|pass(?:word)?|pwd|remark|note)\s*[:：=]\s*/i, '')
    .trim()
}

function isValidCredToken(tok: string): boolean {
  return tok.length > 0 && !/\s/.test(tok)
}
