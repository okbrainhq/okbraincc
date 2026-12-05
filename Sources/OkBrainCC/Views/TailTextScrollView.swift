import AppKit
import SwiftUI

struct TailTextScrollView: NSViewRepresentable {
  let text: String
  let emptyText: String
  var followTail: Bool? = nil
  var accessibilityName: String? = nil

  func makeCoordinator() -> Coordinator {
    Coordinator()
  }

  func makeNSView(context: Context) -> NSScrollView {
    let scrollView = NSScrollView()
    scrollView.borderType = .noBorder
    scrollView.drawsBackground = false
    scrollView.hasVerticalScroller = true
    scrollView.hasHorizontalScroller = false
    scrollView.autohidesScrollers = true

    let textView = NSTextView()
    textView.drawsBackground = false
    textView.isEditable = false
    textView.isSelectable = true
    textView.isRichText = false
    textView.allowsUndo = false
    if let accessibilityName { textView.setAccessibilityLabel(accessibilityName) }
    textView.importsGraphics = false
    textView.font = Self.font
    textView.textColor = .labelColor
    textView.textContainerInset = NSSize(width: 12, height: 12)
    textView.textContainer?.lineFragmentPadding = 0
    textView.textContainer?.widthTracksTextView = true
    textView.textContainer?.containerSize = NSSize(
      width: scrollView.contentSize.width,
      height: CGFloat.greatestFiniteMagnitude
    )
    textView.minSize = NSSize(width: 0, height: 0)
    textView.maxSize = NSSize(
      width: CGFloat.greatestFiniteMagnitude,
      height: CGFloat.greatestFiniteMagnitude
    )
    textView.isHorizontallyResizable = false
    textView.isVerticallyResizable = true
    textView.autoresizingMask = [.width]

    scrollView.documentView = textView
    scrollView.contentView.postsBoundsChangedNotifications = true
    NotificationCenter.default.addObserver(
      context.coordinator,
      selector: #selector(Coordinator.scrollBoundsDidChange(_:)),
      name: NSView.boundsDidChangeNotification,
      object: scrollView.contentView
    )

    return scrollView
  }

  func updateNSView(_ scrollView: NSScrollView, context: Context) {
    guard let textView = scrollView.documentView as? NSTextView else { return }

    let displayText = text.isEmpty ? emptyText : text
    let coordinator = context.coordinator
    let justEnabled = followTail == true && coordinator.lastFollowTail == false
    coordinator.lastFollowTail = followTail
    let selection = textView.selectedRange()
    let previousOrigin = scrollView.contentView.bounds.origin
    let shouldScrollToBottom = followTail != false && (justEnabled ||
      (coordinator.lastRenderedText.isEmpty || coordinator.isFollowingTail) && (followTail == nil || selection.length == 0))

    textView.font = Self.font
    textView.textColor = .labelColor
    textView.textContainer?.containerSize = NSSize(
      width: scrollView.contentSize.width,
      height: CGFloat.greatestFiniteMagnitude
    )

    let previous = coordinator.lastRenderedText
    if previous != displayText {
      coordinator.isProgrammaticScroll = true
      let attributes: [NSAttributedString.Key: Any] = [.font: Self.font, .foregroundColor: NSColor.labelColor]
      if followTail != nil, !previous.isEmpty, displayText.hasPrefix(previous) {
        // Keep the selected text (and copy via Command-C) stable during appends.
        textView.textStorage?.append(NSAttributedString(string: String(displayText.dropFirst(previous.count)), attributes: attributes))
        if selection.length > 0 { textView.setSelectedRange(selection) }
      } else {
        textView.textStorage?.setAttributedString(NSAttributedString(string: displayText, attributes: attributes))
      }
      coordinator.lastRenderedText = displayText
      if followTail != nil && !shouldScrollToBottom {
        scrollView.contentView.scroll(to: previousOrigin)
        scrollView.reflectScrolledClipView(scrollView.contentView)
      }
      coordinator.isProgrammaticScroll = false
    }
    if shouldScrollToBottom {
      coordinator.isFollowingTail = true
      DispatchQueue.main.async { [weak scrollView, weak coordinator] in
        guard let scrollView, let coordinator, coordinator.lastFollowTail != false, coordinator.isFollowingTail else { return }
        coordinator.scrollToBottom(scrollView)
      }
    }
  }

  static func dismantleNSView(_ nsView: NSScrollView, coordinator: Coordinator) {
    NotificationCenter.default.removeObserver(
      coordinator,
      name: NSView.boundsDidChangeNotification,
      object: nsView.contentView
    )
  }

  private static let font = NSFont.monospacedSystemFont(
    ofSize: NSFont.smallSystemFontSize,
    weight: .regular
  )

  final class Coordinator: NSObject {
    var isFollowingTail = true
    var isProgrammaticScroll = false
    var lastRenderedText = ""
    var lastFollowTail: Bool?

    @objc func scrollBoundsDidChange(_ notification: Notification) {
      guard !isProgrammaticScroll,
            let clipView = notification.object as? NSClipView,
            let textView = clipView.documentView as? NSTextView else {
        return
      }

      updateFollowingTailState(from: textView)
    }

    func scrollToBottom(_ scrollView: NSScrollView) {
      guard let textView = scrollView.documentView as? NSTextView else { return }

      isProgrammaticScroll = true
      textView.layoutSubtreeIfNeeded()
      textView.scrollToEndOfDocument(nil)
      scrollView.reflectScrolledClipView(scrollView.contentView)
      isFollowingTail = true

      DispatchQueue.main.async { [weak self] in
        self?.isProgrammaticScroll = false
      }
    }

    private func updateFollowingTailState(from textView: NSTextView) {
      let distanceFromBottom = textView.bounds.maxY - textView.visibleRect.maxY
      isFollowingTail = distanceFromBottom <= 24
    }
  }
}
