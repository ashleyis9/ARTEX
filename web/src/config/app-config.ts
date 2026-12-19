import { t } from "@/i18n";

import packageJson from "../../package.json";

const currentYear = new Date().getFullYear();

export const APP_CONFIG = {
  name: "GO PRO",
  version: packageJson.version,
  copyright: `© ${currentYear}, GO PRO.`,
  meta: {
    title: t("GO PRO — Autonomous Penetration Testing Console"),
    description: t("Console for the LLM-driven autonomous penetration testing system"),
  },
};
