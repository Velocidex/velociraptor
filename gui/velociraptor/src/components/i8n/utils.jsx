

export default function hex2a(hexx) {
    var hex = hexx.toString(); //force conversion
    var bytes = new Uint8Array(hex.length / 2);
    for (var i = 0; i < bytes.length; i += 1)
        bytes[i] = parseInt(hex.substr(i * 2, 2), 16);
    return new TextDecoder().decode(bytes);
}

const DURATION_UNITS = [
    ["years", 31557600],
    ["months", 2629800],
    ["weeks", 604800],
    ["days", 86400],
    ["hours", 3600],
    ["minutes", 60],
    ["seconds", 1],
];

// Format a millisecond duration using the same unit breakdown that
// humanize-duration produced, but with the browser's localizations.
export function formatDuration(difference, locale) {
    const totalSeconds = Math.round(Math.abs(difference) / 1000);
    if (totalSeconds === 0) {
        return new Intl.NumberFormat(locale, {
            style: "unit",
            unit: "second",
            unitDisplay: "long",
        }).format(0);
    }

    const duration = {};
    let remaining = totalSeconds;
    DURATION_UNITS.forEach(([unit, seconds]) => {
        const value = Math.floor(remaining / seconds);
        if (value > 0) {
            duration[unit] = value;
            remaining -= value * seconds;
        }
    });

    return new Intl.DurationFormat(locale, {style: "long"}).format(duration);
}
