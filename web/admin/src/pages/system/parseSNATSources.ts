export const parseSNATSources = (v: string) => v.split(",").map((a) => a.trim()).filter(Boolean)
