const rt = globalThis.__VW_ST_RUNTIME__;
export const {
    importFromExternalUrl,
    uuidv4,
    debounce,
    cancelDebounce,
    throttle,
    delay,
    clamp,
    isTrueBoolean,
    isFalseBoolean,
    escapeHtml,
    escapeRegex,
    stringFormat,
    getStringHash,
    removeFromArray,
    onlyUnique,
    getBase64Async,
    getFileText,
    parseJsonFile,
    copyText,
    download,
    waitUntilCondition,
    getValueByPath,
    setValueByPath,
    timestampToMoment,
    humanizedDateTime,
    isMobile,
} = rt;

export const escapeHTML = escapeHtml,
    regexEscape = escapeRegex,
    trimToEndSentence = (s) => s.replace(/[^.!?]*$/, ''),
    getUniqueName = (name, exists) => {
        let n = name,
            i = 1;
        while (exists(n)) n = name + ' (' + i++ + ')';
        return n;
    };
export const sanitizeFilename = (s) => s.replace(/[:*?"<>|\\/]/g, '_');
export const isValidUrl = (s) => URL.canParse(s);
export const getSortableDelay = () => (rt.isMobile() ? 750 : 50);
export const saveBase64AsFile = async (data, user, name, ext) =>
    download(await (await fetch('data:application/octet-stream;base64,' + data)).blob(), name + '.' + ext);
export class Stopwatch {
    constructor(interval) {
        this.interval = Number.isFinite(interval) && interval > 0 ? interval : 1;
        this.lastAction = Date.now();
    }
    async tick(action) {
        if (Date.now() - this.lastAction < this.interval) return;
        await action();
        this.lastAction = Date.now();
    }
}
export const getCharaFilename = (id, { manualAvatarKey } = {}) =>
    (manualAvatarKey ?? rt.characters[id ?? rt.this_chid]?.avatar)?.replace(/\.[^/.]+$/, '') ?? null;
export const getSanitizedFilename = async (name) => sanitizeFilename(name).replace(/[. ]+$/, '');
export const isDataURL = (value) => /^data:[^,]*,/i.test(value);
export async function getImageSizeFromDataURL(url) {
    const image = new Image();
    image.src = url;
    await image.decode();
    return { width: image.naturalWidth, height: image.naturalHeight };
}
export async function ensureImageFormatSupported(file) {
    if (/^image\/(jpeg|png|gif|webp|avif)$/i.test(file.type)) return file;
    const bitmap = await createImageBitmap(file);
    const canvas = document.createElement('canvas');
    canvas.width = bitmap.width;
    canvas.height = bitmap.height;
    canvas.getContext('2d').drawImage(bitmap, 0, 0);
    bitmap.close();
    const blob = await new Promise((resolve) => canvas.toBlob(resolve));
    if (!blob) throw Error('PNG conversion failed');
    return new File([blob], file.name.replace(/\.[^.]+$/, '') + '.png', { type: 'image/png' });
}
export const showFontAwesomePicker = async () => window.prompt('Font Awesome icon class', 'fa-star');
