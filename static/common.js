// Shared browser helpers. The server cutoff is Dec/Mar/Jun/Sep 1; the UI
// shows the last editable day, one day earlier. JavaScript months are 0-based,
// so deadlineMonth 11 is December.
var quarterConfig = {
    'Q1': { deadlineMonth: 11, deadlineDay: 1 },
    'Q2': { deadlineMonth: 2, deadlineDay: 1 },
    'Q3': { deadlineMonth: 5, deadlineDay: 1 },
    'Q4': { deadlineMonth: 8, deadlineDay: 1 }
};

function getDeadlineYear(quarter, quarterYear) {
    return quarter === 'Q1' ? quarterYear - 1 : quarterYear;
}

function getNextDeadline(now) {
    now = now || new Date();
    const year = now.getFullYear();
    const deadlines = [];

    for (const quarter in quarterConfig) {
        const config = quarterConfig[quarter];
        for (const quarterYear of [year - 1, year, year + 1]) {
            deadlines.push(new Date(
                getDeadlineYear(quarter, quarterYear),
                config.deadlineMonth,
                config.deadlineDay
            ));
        }
    }

    deadlines.sort((a, b) => a - b);
    return deadlines.find(deadline => deadline >= now);
}

// Single escape helper for values that go into innerHTML.
function escapeHtml(value) {
    return String(value ?? '').replace(/[&<>"']/g, ch => ({
        '&': '&amp;',
        '<': '&lt;',
        '>': '&gt;',
        '"': '&quot;',
        "'": '&#39;'
    }[ch]));
}
