/* Pure selection/size rules shared by the UI. No network. */
const FormatLogic = (() => {
  const empty = () => ({video:'', audio:'', muxed:'', expert:''});
  function restore(expression, formats) {
    const result = empty(), text = expression.trim();
    if (!text) return result;
    if (!/^[A-Za-z0-9_.-]+(?:\+[A-Za-z0-9_.-]+)?$/.test(text)) return {...result,expert:text};
    const ids = text.split('+');
    for (const id of ids) {
      const item = formats.find(f => f.format_id === id);
      if (!item || !['audio','video','muxed'].includes(item.kind) || result[item.kind]) return {...empty(),expert:text};
      result[item.kind] = id;
    }
    if (result.muxed && ids.length !== 1) return {...empty(),expert:text};
    return result;
  }
  function expression(selection) {
    return selection.expert || selection.muxed || [selection.video,selection.audio].filter(Boolean).join('+');
  }
  function choose(selection, item, role, replaceMuxed=false) {
    const kind = item.kind === 'unknown' ? role : item.kind;
    if (!['audio','video','muxed'].includes(kind)) return selection;
    if (kind === 'audio' && selection.muxed && !replaceMuxed) return selection;
    if (kind === 'muxed') return {...empty(),muxed:item.format_id};
    const next = {...selection,expert:'',muxed:''};
    next[kind] = item.format_id;
    return next;
  }
  const valid = value => typeof value === 'number' && Number.isFinite(value) && value > 0;
  function estimate(formats, text, options={}) {
    if (options.mode && options.mode !== 'manual') return {pending:true,conversion:options.mode==='audio'};
    const selected = restore(text, formats);
    if (!text || selected.expert) return {pending:true};
    const ids = [selected.muxed,selected.video,selected.audio].filter(Boolean);
    let known = 0, unknown = 0, approximate = false;
    for (const id of ids) {
      const item = formats.find(f => f.format_id === id);
      if (!item) { unknown++; continue; }
      let size = item.size_bytes, source = item.size_source;
      if (options.section) {
        const duration = valid(item.duration) ? Math.min(options.section,Math.max(0,item.duration-(options.sectionStart||0))) : options.section;
        if (!valid(duration)) size = null;
        else if (valid(item.bitrate)) size = duration * item.bitrate * 1000 / 8;
        else if (valid(item.duration) && valid(size)) size *= Math.min(1,duration/item.duration);
        else size = null;
        source = 'bitrate_estimate';
      }
      if (valid(size)) {known += size; approximate ||= source !== 'exact';} else unknown++;
    }
    return {known:known||null,unknown,approximate,conversion:!!options.conversion};
  }
  function describe(result, bytes, t) {
    const tr = typeof t === 'function' ? t : (k, p) => {
      const defaults = {
        'format_estimate.pending_base': 'Оценка появится после определения потоков',
        'format_estimate.pending_conversion': '; размер после аудиоконвертации неизвестен',
        'format_estimate.pending_expert': ' (экспертное выражение ещё не разрешено)',
        'format_estimate.unknown': 'Размер неизвестен',
        'format_estimate.partial': `Известная часть: ${p?.known}; размер другой дорожки неизвестен`,
        'format_estimate.approx_prefix': 'Примерно ',
        'format_estimate.conversion': `Исходный размер: ${p?.size}; размер после конвертации неизвестен`
      };
      return defaults[k] || k;
    };
    if (result.pending) {
      return tr('format_estimate.pending_base') + (result.conversion ? tr('format_estimate.pending_conversion') : tr('format_estimate.pending_expert'));
    }
    let text = result.known == null
      ? tr('format_estimate.unknown')
      : result.unknown
        ? tr('format_estimate.partial', { known: bytes(result.known) })
        : `${result.approximate ? tr('format_estimate.approx_prefix') : ''}${bytes(result.known)}`;
    if (result.conversion) text = tr('format_estimate.conversion', { size: text });
    return text;
  }
  return {empty,restore,expression,choose,estimate,describe};
})();
