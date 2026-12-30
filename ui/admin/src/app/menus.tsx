import { Menu } from "@yakihyuk0728/stratum-ui";
import { useNavigate } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { RiComputerLine, RiLogoutBoxRLine, RiMoonLine, RiSunLine, RiTranslate2, RiUser3Line, RiUserSettingsLine } from "@remixicon/react";
import { Dropdown, DropdownItem } from "../components/Popover";
import { languages, setLanguage, useLanguage, useT } from "../i18n";
import { sessionQuery } from "./queries";
import { useSignOut } from "./signout";
import { setTheme, themeModes, useTheme } from "./theme";

const themeIcons = { light: RiSunLine, dark: RiMoonLine, auto: RiComputerLine };
// Language names stay in their own language so either can be found.
const languageNames = { ko: "한국어", en: "English" };

export function ThemeMenu() {
  const t = useT();
  const mode = useTheme();
  return (
    <Dropdown label={t("menu.theme")} heading={t("menu.theme")} icon={themeIcons[mode]} align="start">
      <Menu.RadioGroup value={mode} onValueChange={(next) => {
        const choice = themeModes.find((value) => value === next);
        if (choice) setTheme(choice);
      }}>
        {themeModes.map((option) => {
          const Icon = themeIcons[option];
          return <Menu.RadioItem key={option} value={option} icon={<Icon size={16} aria-hidden />}>{t(`theme.${option}`)}</Menu.RadioItem>;
        })}
      </Menu.RadioGroup>
    </Dropdown>
  );
}

export function LanguageMenu() {
  const t = useT();
  const language = useLanguage();
  return (
    <Dropdown label={t("menu.language")} heading={t("menu.language")} icon={RiTranslate2} align="start">
      <Menu.RadioGroup value={language} onValueChange={(next) => {
        const choice = languages.find((value) => value === next);
        if (choice) void setLanguage(choice);
      }}>
        {languages.map((option) => (
          <Menu.RadioItem key={option} value={option}><span lang={option}>{languageNames[option]}</span></Menu.RadioItem>
        ))}
      </Menu.RadioGroup>
    </Dropdown>
  );
}

export function AccountMenu() {
  const t = useT();
  const navigate = useNavigate();
  const { data: session } = useQuery(sessionQuery);
  const signOut = useSignOut();
  return (
    <Dropdown label={t("menu.account")} heading={session?.administrator.email} text={session?.administrator.email} icon={RiUser3Line} align="start">
      <DropdownItem icon={RiUserSettingsLine} onSelect={() => navigate("/profile")}>
        {t("account.profile")}
      </DropdownItem>
      <DropdownItem icon={RiLogoutBoxRLine} onSelect={() => signOut()}>
        {t("account.signOut")}
      </DropdownItem>
    </Dropdown>
  );
}
