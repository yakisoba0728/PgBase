import { Tabs as StratumTabs } from "@yakihyuk0728/stratum-ui";

interface TabsProps<T extends string> {
  label: string;
  tabs: { value: T; label: string }[];
  value: T;
  onChange: (value: T) => void;
}

export function Tabs<T extends string>({ label, tabs, value, onChange }: TabsProps<T>) {
  function select(next: string) {
    const tab = tabs.find((item) => item.value === next);
    if (tab) onChange(tab.value);
  }
  return (
    <StratumTabs value={value} onValueChange={select}>
      <StratumTabs.List aria-label={label}>
        {tabs.map((tab) => (
          <StratumTabs.Tab key={tab.value} value={tab.value} aria-controls={undefined}>
            {tab.label}
          </StratumTabs.Tab>
        ))}
      </StratumTabs.List>
    </StratumTabs>
  );
}
