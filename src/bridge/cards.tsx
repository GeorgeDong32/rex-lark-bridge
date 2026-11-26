/** @jsxImportSource chat */
import { Card, CardText, type ChatElement } from "chat";
import type { CardSpec } from "./cards.ts";

/** Lark card 2.0 via the Chat SDK JSX runtime; code goes in a fenced block inside a markdown element. */
export function renderCard(spec: CardSpec): ChatElement {
  return (
    <Card title={spec.title} subtitle={spec.subtitle}>
      {spec.paragraphs.map((p, i) => (
        <CardText key={`p${i}`}>{p}</CardText>
      ))}
      {spec.code !== undefined && <CardText>{"```\n" + spec.code + "\n```"}</CardText>}
      {spec.note && <CardText>{spec.note}</CardText>}
    </Card>
  );
}
