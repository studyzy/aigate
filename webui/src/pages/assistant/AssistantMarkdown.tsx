import Markdown from "react-markdown";
import remarkGfm from "remark-gfm";

/** AssistantMarkdown 仅用 react-markdown+remark-gfm；禁用远程图片并限制链接协议。 */
export function AssistantMarkdown({ text }: { text: string }) {
  return (
    <div className="md-body text-sm leading-relaxed">
      <Markdown
        remarkPlugins={[remarkGfm]}
        components={{
          a: ({ href, children }) => {
            if (href && /^https?:\/\//i.test(href)) {
              return (
                <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex min-h-11 items-center">
                  {children}
                </a>
              );
            }
            return <span>{children}</span>;
          },
          img: ({ src, alt }) => {
            const href = typeof src === "string" ? src : "";
            const label = alt || href || "image";
            if (/^https?:\/\//i.test(href)) {
              return (
                <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex min-h-11 items-center">
                  [image: {label}]
                </a>
              );
            }
            return <span>[image: {label}]</span>;
          },
        }}
      >
        {text}
      </Markdown>
    </div>
  );
}
