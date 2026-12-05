export interface FourCharStamp {
  mode: 'short' | 'grid'
  top: string
  bottom: string
}

/**
 * Extracts a crisp 2x2 four-character stamp from account remark (or username fallback)
 * for high recognizability in the 54px collapsed sidebar rail.
 */
export function buildFourCharStamp(remark: string, username: string): FourCharStamp {
  const trimmedRemark = (remark || '').trim()
  if (trimmedRemark !== '') {
    const clean = trimmedRemark.replace(/[\s·\-_./|()（）【】\[\]]+/g, '')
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

export function accountLabel(remark: string, username: string): string {
  const r = (remark || '').trim()
  return r !== '' ? r : username
}
