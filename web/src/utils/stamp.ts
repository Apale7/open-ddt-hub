export interface FourCharStamp {
  mode: 'short' | 'grid'
  top: string
  bottom: string
}

/**
 * Extracts a crisp 2x2 four-character stamp from account remark (or username fallback)
 * for high recognizability in the 54px collapsed sidebar rail.
 */
export function buildFourCharStamp(remark: string, username: string, roleNick?: string): FourCharStamp {
  const preferred = (remark || '').trim() || (roleNick || '').trim()
  if (preferred !== '') {
    const clean = preferred.replace(/[\s·\-_./|()（）【】\[\]]+/g, '')
    const chars = Array.from(clean)
    if (chars.length <= 2) {
      return { mode: 'short', top: chars.join(''), bottom: '' }
    }
    if (chars.length === 3) {
      return { mode: 'grid', top: chars[0] + chars[1], bottom: chars[2] + '\u3000' }
    }
    const digitMatch = clean.match(/(\d+号?|\d+)$/)
    if (chars.length > 4 && digitMatch) {
      const tail = Array.from(digitMatch[1]).slice(-2)
      if (tail.length === 2) {
        return { mode: 'grid', top: chars[0] + chars[1], bottom: tail[0] + tail[1] }
      }
      if (tail.length === 1) {
        return { mode: 'grid', top: chars[0] + chars[1], bottom: chars[2] + tail[0] }
      }
    }
    return { mode: 'grid', top: chars[0] + chars[1], bottom: chars[2] + chars[3] }
  }

  const cleanUser = (username || '').replace(/[^a-zA-Z0-9\u4e00-\u9fa5]/g, '').toUpperCase()
  const chars = Array.from(cleanUser)
  if (chars.length <= 2) {
    return { mode: 'short', top: cleanUser || '号', bottom: '' }
  }
  if (chars.length <= 4) {
    return {
      mode: 'grid',
      top: (chars[0] || '') + (chars[1] || ''),
      bottom: (chars[2] || '') + (chars[3] || ''),
    }
  }
  // Keep prefix + trailing suffix digits distinct (e.g. farm_ivan_02 -> FA / 02)
  return {
    mode: 'grid',
    top: chars[0] + chars[1],
    bottom: chars[chars.length - 2] + chars[chars.length - 1],
  }
}

export function accountLabel(remark: string, username: string, roleNick?: string): string {
  const r = (remark || '').trim()
  if (r !== '') return r
  const nick = (roleNick || '').trim()
  if (nick !== '') return nick
  return username
}
