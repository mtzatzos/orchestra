import { useState } from "react";

/** "light dark" follows the system. The colors in styles.css obey color-scheme. */
export type Theme = "light dark" | "light" | "dark";

const read = () => (localStorage.getItem("theme") ?? "light dark") as Theme;

function apply(theme: Theme) {
  document.documentElement.style.colorScheme = theme;
}

apply(read()); // before the first render

/** The theme that the user selected. The browser keeps it. */
export function useTheme(): [Theme, (theme: Theme) => void] {
  const [theme, setTheme] = useState(read);
  return [
    theme,
    (next) => {
      localStorage.setItem("theme", next);
      apply(next);
      setTheme(next);
    },
  ];
}
