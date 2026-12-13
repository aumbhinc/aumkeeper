(() => {
    const controls = document.querySelector("[data-description-draft]");
    if (!controls) return;

    const form = controls.closest("form");
    const description = form.elements.namedItem("description");
    const name = form.elements.namedItem("name");
    const preview = controls.querySelector("[data-draft-preview]");
    const draftText = controls.querySelector("[data-draft-text]");
    const status = controls.querySelector("[data-draft-status]");

    function value(field) {
        return (form.elements.namedItem(field)?.value ?? "").trim().replace(/\s+/g, " ");
    }

    function words(text) {
        return text.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, " ").trim();
    }

    function sentence(text) {
        return /[.!?]$/.test(text) ? text : text + ".";
    }

    controls.hidden = false;
    controls.querySelector("[data-draft-generate]").addEventListener("click", () => {
        const title = value("name");
        if (!title) {
            preview.hidden = true;
            status.textContent = "Enter a product name to draft a description.";
            name.focus();
            return;
        }

        const brand = value("brand");
        const category = value("category");
        const unit = value("unit");
        const normalizedBrand = words(brand);
        const hasBrand = !normalizedBrand || (" " + words(title) + " ").includes(" " + normalizedBrand + " ");
        const parts = [sentence(hasBrand ? title : brand + " " + title)];
        if (category && words(category) !== words(title)) parts.push(sentence("Category: " + category));
        if (unit && unit.toLowerCase() !== "each") parts.push(sentence("Selling unit: " + unit));

        draftText.textContent = parts.join(" ");
        status.textContent = description.value.trim()
            ? "Review the draft before replacing the current description."
            : "Review the draft before adding it.";
        preview.hidden = false;
    });

    controls.querySelector("[data-draft-apply]").addEventListener("click", () => {
        if (preview.hidden) return;
        description.value = draftText.textContent;
        preview.hidden = true;
        status.textContent = "Draft added. Edit it before saving if needed.";
        description.focus();
    });
})();
